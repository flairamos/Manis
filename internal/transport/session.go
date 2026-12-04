// Package transport implements UDP candidate gathering, NAT hole punching and
// a QUIC endpoint multiplexed on the same UDP socket.
package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/protocol"
)

// Role determines whether the endpoint accepts or dials the QUIC connection.
type Role int

const (
	RoleAgent Role = iota
	RoleViewer
)

const (
	punchRequest  byte = 1
	punchResponse byte = 2
	punchLifetime      = 45 * time.Second
)

var punchMagic = []byte{0x01, 'M', 'N', 'S', '1'}

// Session owns one UDP socket for a single remote-control session.  The socket
// carries both the hole-punch probes and the QUIC packets.
type Session struct {
	ID   string
	Role Role

	conn     *net.UDPConn
	tr       *quic.Transport
	listener *quic.Listener

	log *slog.Logger

	done      chan struct{}
	closeOnce sync.Once
	punchOnce sync.Once
	cancel    context.CancelFunc

	peerMu      sync.Mutex
	confirmed   map[string]*net.UDPAddr
	confirmedCh chan *net.UDPAddr
	lastReply   map[string]time.Time

	punchMu    sync.Mutex
	punchPeers []protocol.Candidate
}

// NewSession binds a UDP socket and gathers candidates.  Call Listen for the
// agent or Dial for the viewer.
func NewSession(id string, role Role, stunServers []string, log *slog.Logger) (*Session, []protocol.Candidate, error) {
	if log == nil {
		log = slog.Default()
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, nil, fmt.Errorf("bind UDP: %w", err)
	}
	_ = conn.SetReadBuffer(4 << 20)
	_ = conn.SetWriteBuffer(4 << 20)
	candidates := GatherCandidates(conn, stunServers)
	if len(candidates) == 0 {
		conn.Close()
		return nil, nil, errors.New("no network candidates found")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		ID:          id,
		Role:        role,
		conn:        conn,
		tr:          &quic.Transport{Conn: conn},
		log:         log.With("session", id),
		done:        make(chan struct{}),
		cancel:      cancel,
		confirmed:   make(map[string]*net.UDPAddr),
		confirmedCh: make(chan *net.UDPAddr, 8),
		lastReply:   make(map[string]time.Time),
	}
	go s.nonQUICLoop(ctx)
	return s, candidates, nil
}

// LocalAddr is the local UDP address.
func (s *Session) LocalAddr() *net.UDPAddr {
	return s.conn.LocalAddr().(*net.UDPAddr)
}

// Listen starts accepting QUIC connections.  The agent calls this before
// advertising candidates.
func (s *Session) Listen(tlsConf *tls.Config, quicConf *quic.Config) error {
	ln, err := s.tr.Listen(tlsConf, quicConf)
	if err != nil {
		return fmt.Errorf("QUIC listen: %w", err)
	}
	s.listener = ln
	return nil
}

// Accept waits for the viewer's QUIC connection.
func (s *Session) Accept(ctx context.Context) (*quic.Conn, error) {
	if s.listener == nil {
		return nil, errors.New("listener not started")
	}
	return s.listener.Accept(ctx)
}

// Dial punches to the peer candidates and then opens a QUIC connection.  If a
// hole-punch response reveals the peer's real source address, that address is
// preferred.
func (s *Session) Dial(ctx context.Context, peers []protocol.Candidate, tlsConf *tls.Config, quicConf *quic.Config) (*quic.Conn, error) {
	s.StartPunch(peers)
	confirmed := s.waitConfirmed(ctx, 6500*time.Millisecond)
	if confirmed != nil {
		s.log.Info("hole punch confirmed", "peer", confirmed.String())
		dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		conn, err := s.tr.Dial(dialCtx, confirmed, tlsConf, quicConf)
		if err == nil {
			return conn, nil
		}
		s.log.Warn("QUIC dial to punched address failed", "peer", confirmed.String(), "err", err)
	}

	// Fallback: try the advertised candidates in priority order.  This also
	// covers LAN connections where hole punching is unnecessary.
	for _, c := range dialCandidates(peers) {
		addr := &net.UDPAddr{IP: net.ParseIP(c.IP), Port: c.Port}
		dialCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		conn, err := s.tr.Dial(dialCtx, addr, tlsConf, quicConf)
		cancel()
		if err == nil {
			s.log.Info("QUIC connected via candidate", "peer", addr.String(), "kind", c.Kind)
			return conn, nil
		}
		s.log.Debug("candidate failed", "peer", addr.String(), "kind", c.Kind, "err", err)
	}
	return nil, errors.New("direct P2P connection failed: no reachable candidate (relay is disabled)")
}

// StartPunch begins sending hole-punch probes to the peer candidates.  It is
// safe to call more than once; the candidate list is merged.
func (s *Session) StartPunch(peers []protocol.Candidate) {
	s.punchMu.Lock()
	s.punchPeers = mergeCandidates(s.punchPeers, peers)
	s.punchMu.Unlock()

	s.punchOnce.Do(func() {
		go s.punchLoop()
	})
}

func (s *Session) punchLoop() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(punchLifetime)
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if time.Now().After(deadline) {
				return
			}
			s.punchMu.Lock()
			peers := append([]protocol.Candidate(nil), s.punchPeers...)
			s.punchMu.Unlock()
			for _, c := range peers {
				addr := &net.UDPAddr{IP: net.ParseIP(c.IP), Port: c.Port}
				if addr.IP == nil {
					continue
				}
				s.sendPunch(addr, punchRequest)
			}
		}
	}
}

func (s *Session) sendPunch(addr *net.UDPAddr, typ byte) {
	pkt := buildPunchPacket(s.ID, typ)
	_, _ = s.conn.WriteToUDP(pkt, addr)
}

func (s *Session) nonQUICLoop(ctx context.Context) {
	buf := make([]byte, 2048)
	for {
		n, addr, err := s.tr.ReadNonQUICPacket(ctx, buf)
		if err != nil {
			return
		}
		if n < len(punchMagic)+17 {
			continue
		}
		if !bytes.HasPrefix(buf[:n], punchMagic) {
			continue
		}
		tag := sha256.Sum256([]byte(s.ID))
		if !bytes.Equal(buf[len(punchMagic):len(punchMagic)+16], tag[:16]) {
			continue
		}
		typ := buf[len(punchMagic)+16]
		udpAddr, ok := addr.(*net.UDPAddr)
		if !ok {
			continue
		}
		switch typ {
		case punchRequest:
			s.addConfirmed(udpAddr)
			s.replyPunch(udpAddr)
		case punchResponse:
			s.addConfirmed(udpAddr)
		}
	}
}

func (s *Session) replyPunch(addr *net.UDPAddr) {
	key := addr.String()
	now := time.Now()
	s.peerMu.Lock()
	if last, ok := s.lastReply[key]; ok && now.Sub(last) < 300*time.Millisecond {
		s.peerMu.Unlock()
		return
	}
	s.lastReply[key] = now
	s.peerMu.Unlock()
	s.sendPunch(addr, punchResponse)
}

func (s *Session) addConfirmed(addr *net.UDPAddr) {
	key := addr.String()
	s.peerMu.Lock()
	if _, ok := s.confirmed[key]; ok {
		s.peerMu.Unlock()
		return
	}
	cp := *addr
	cp.IP = append(net.IP(nil), addr.IP...)
	s.confirmed[key] = &cp
	s.peerMu.Unlock()
	select {
	case s.confirmedCh <- &cp:
	default:
	}
}

func (s *Session) waitConfirmed(ctx context.Context, timeout time.Duration) *net.UDPAddr {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case addr := <-s.confirmedCh:
		return addr
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return nil
	case <-s.done:
		return nil
	}
}

// Close releases the UDP socket and QUIC transport.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		close(s.done)
		if s.listener != nil {
			_ = s.listener.Close()
		}
		_ = s.tr.Close()
		_ = s.conn.Close()
	})
	return nil
}

func buildPunchPacket(id string, typ byte) []byte {
	tag := sha256.Sum256([]byte(id))
	pkt := make([]byte, 0, len(punchMagic)+17)
	pkt = append(pkt, punchMagic...)
	pkt = append(pkt, tag[:16]...)
	pkt = append(pkt, typ)
	return pkt
}

func dialCandidates(in []protocol.Candidate) []protocol.Candidate {
	out := append([]protocol.Candidate(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority > out[j].Priority })
	seen := make(map[string]bool)
	var dedup []protocol.Candidate
	for _, c := range out {
		if net.ParseIP(c.IP) == nil {
			continue
		}
		k := fmt.Sprintf("%s:%d", c.IP, c.Port)
		if seen[k] {
			continue
		}
		seen[k] = true
		dedup = append(dedup, c)
		if len(dedup) >= 12 {
			break
		}
	}
	return dedup
}

func mergeCandidates(a, b []protocol.Candidate) []protocol.Candidate {
	seen := make(map[string]bool)
	out := make([]protocol.Candidate, 0, len(a)+len(b))
	for _, c := range append(append([]protocol.Candidate(nil), a...), b...) {
		k := fmt.Sprintf("%s:%d", c.IP, c.Port)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}
