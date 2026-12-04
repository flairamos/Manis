package transport

import (
	"encoding/binary"
	"net"
	"testing"
)

func TestSTUNResponseParsing(t *testing.T) {
	var tx [12]byte
	copy(tx[:], []byte("abcdefghijkl"))
	ip := net.IPv4(203, 0, 113, 9).To4()
	port := 54321

	attr := make([]byte, 12)
	binary.BigEndian.PutUint16(attr[0:2], attrXORMappedAddr)
	binary.BigEndian.PutUint16(attr[2:4], 8)
	attr[5] = 0x01
	binary.BigEndian.PutUint16(attr[6:8], uint16(port)^0x2112)
	cookie := []byte{0x21, 0x12, 0xA4, 0x42}
	for i := 0; i < 4; i++ {
		attr[8+i] = ip[i] ^ cookie[i]
	}

	pkt := make([]byte, 20+len(attr))
	binary.BigEndian.PutUint16(pkt[0:2], stunBindingResponse)
	binary.BigEndian.PutUint16(pkt[2:4], uint16(len(attr)))
	binary.BigEndian.PutUint32(pkt[4:8], stunMagicCookie)
	copy(pkt[8:20], tx[:])
	copy(pkt[20:], attr)

	res, gotTx, err := parseSTUNResponse(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if gotTx != tx {
		t.Fatalf("transaction mismatch")
	}
	if !res.ip.Equal(ip) || res.port != port {
		t.Fatalf("got %s:%d, want %s:%d", res.ip, res.port, ip, port)
	}
}

func TestSTUNRequest(t *testing.T) {
	var tx [12]byte
	copy(tx[:], []byte("abcdefghijkl"))
	b := buildSTUNRequest(tx)
	if len(b) != 20 {
		t.Fatalf("len=%d", len(b))
	}
	if binary.BigEndian.Uint16(b[0:2]) != stunBindingRequest {
		t.Fatal("wrong type")
	}
	if binary.BigEndian.Uint32(b[4:8]) != stunMagicCookie {
		t.Fatal("wrong cookie")
	}
}
