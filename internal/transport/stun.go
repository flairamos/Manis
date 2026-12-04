package transport

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"time"

	"manis/internal/protocol"
)

// DefaultSTUNServers are public, well-known STUN services.  They are only used
// to discover the NAT mapping; no application traffic is sent to them.
var DefaultSTUNServers = []string{
	"stun.cloudflare.com:3478",
	"stun.l.google.com:19302",
	"stun.qq.com:3478",
	"stun.miwifi.com:3478",
	"stun.chat.bilibili.com:3478",
}

const (
	stunBindingRequest  = 0x0001
	stunBindingResponse = 0x0101
	stunMagicCookie     = 0x2112A442
	attrMappedAddress   = 0x0001
	attrXORMappedAddr   = 0x0020
)

type stunResult struct {
	ip   net.IP
	port int
}

// GatherCandidates discovers host addresses and server-reflexive addresses on
// the supplied UDP socket.  It must be called before the socket is handed to
// quic-go.
func GatherCandidates(conn *net.UDPConn, servers []string) []protocol.Candidate {
	localPort := conn.LocalAddr().(*net.UDPAddr).Port
	seen := make(map[string]bool)
	var out []protocol.Candidate
	add := func(kind, ip string, port, priority int) {
		if ip == "" || port <= 0 || port > 65535 {
			return
		}
		key := fmt.Sprintf("%s:%d", ip, port)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, protocol.Candidate{Kind: kind, IP: ip, Port: port, Priority: priority})
	}

	// Host candidates.  Loopback is useful for same-machine testing.
	for _, ip := range localIPv4s() {
		add("host", ip, localPort, 100)
	}
	add("host", "127.0.0.1", localPort, 95)

	if servers == nil {
		servers = DefaultSTUNServers
	}
	results := querySTUN(conn, servers)
	for _, r := range results {
		ip := r.ip.String()
		add("srflx", ip, r.port, 80)
		// Symmetric NATs allocate a different mapping per destination.  If
		// the NAT allocates ports sequentially, one of these neighbours is
		// the mapping the peer will see.  Both sides probe them.
		for d := 1; d <= 6; d++ {
			add("predicted", ip, r.port+d, 20)
			if r.port-d > 0 {
				add("predicted", ip, r.port-d, 20)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority > out[j].Priority })
	return out
}

func localIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip4 := ip.To4(); ip4 != nil && !ip4.IsLoopback() {
				out = append(out, ip4.String())
			}
		}
	}
	return out
}

// querySTUN sends Binding requests to every server at once and collects the
// first response from each.  This keeps first-frame latency low.
func querySTUN(conn *net.UDPConn, servers []string) []stunResult {
	type pending struct {
		addr *net.UDPAddr
		tx   [12]byte
	}
	txToServer := make(map[string]*net.UDPAddr)
	var pendingList []pending
	for _, s := range servers {
		addr, err := net.ResolveUDPAddr("udp4", s)
		if err != nil {
			continue
		}
		var tx [12]byte
		if _, err := rand.Read(tx[:]); err != nil {
			continue
		}
		req := buildSTUNRequest(tx)
		if _, err := conn.WriteToUDP(req, addr); err != nil {
			continue
		}
		key := string(tx[:])
		txToServer[key] = addr
		pendingList = append(pendingList, pending{addr: addr, tx: tx})
	}
	if len(pendingList) == 0 {
		return nil
	}

	deadline := time.Now().Add(1200 * time.Millisecond)
	_ = conn.SetReadDeadline(deadline)
	defer conn.SetReadDeadline(time.Time{})

	seen := make(map[string]bool)
	var out []stunResult
	buf := make([]byte, 1500)
	for len(out) < len(pendingList) {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break
			}
			break
		}
		res, tx, err := parseSTUNResponse(buf[:n])
		if err != nil {
			continue
		}
		key := string(tx[:])
		if _, ok := txToServer[key]; !ok {
			continue
		}
		ipKey := res.ip.String() + ":" + fmt.Sprint(res.port)
		if seen[ipKey] {
			continue
		}
		seen[ipKey] = true
		out = append(out, res)
	}
	return out
}

func buildSTUNRequest(tx [12]byte) []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b[0:2], stunBindingRequest)
	binary.BigEndian.PutUint16(b[2:4], 0)
	binary.BigEndian.PutUint32(b[4:8], stunMagicCookie)
	copy(b[8:20], tx[:])
	return b
}

func parseSTUNResponse(b []byte) (stunResult, [12]byte, error) {
	var zero [12]byte
	var tx [12]byte
	if len(b) < 20 {
		return stunResult{}, zero, errors.New("short STUN packet")
	}
	if binary.BigEndian.Uint16(b[0:2]) != stunBindingResponse {
		return stunResult{}, zero, errors.New("not a Binding success response")
	}
	if binary.BigEndian.Uint32(b[4:8]) != stunMagicCookie {
		return stunResult{}, zero, errors.New("bad STUN magic cookie")
	}
	copy(tx[:], b[8:20])
	length := int(binary.BigEndian.Uint16(b[2:4]))
	if 20+length > len(b) {
		return stunResult{}, zero, errors.New("truncated STUN attributes")
	}
	attrs := b[20 : 20+length]
	var mapped *stunResult
	for len(attrs) >= 4 {
		typ := binary.BigEndian.Uint16(attrs[0:2])
		l := int(binary.BigEndian.Uint16(attrs[2:4]))
		attrs = attrs[4:]
		if l > len(attrs) {
			break
		}
		val := attrs[:l]
		attrs = attrs[l:]
		// Attributes are padded to a 4-byte boundary.
		if pad := (4 - l%4) % 4; pad > 0 && pad <= len(attrs) {
			attrs = attrs[pad:]
		}
		switch typ {
		case attrXORMappedAddr:
			r, err := parseMapped(val, true)
			if err == nil {
				mapped = &r
			}
		case attrMappedAddress:
			r, err := parseMapped(val, false)
			if err == nil {
				mapped = &r
			}
		}
	}
	if mapped == nil {
		return stunResult{}, zero, errors.New("STUN response has no mapped address")
	}
	return *mapped, tx, nil
}

func parseMapped(v []byte, xor bool) (stunResult, error) {
	if len(v) < 8 {
		return stunResult{}, errors.New("short mapped address")
	}
	family := v[1]
	port := int(binary.BigEndian.Uint16(v[2:4]))
	ip := make(net.IP, 4)
	copy(ip, v[4:8])
	if xor {
		port ^= 0x2112
		cookie := make([]byte, 4)
		binary.BigEndian.PutUint32(cookie, stunMagicCookie)
		for i := 0; i < 4; i++ {
			ip[i] ^= cookie[i]
		}
	}
	if family != 0x01 {
		return stunResult{}, errors.New("unsupported address family")
	}
	return stunResult{ip: ip, port: port}, nil
}
