package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
)

// Decode a possibly compressed name while retaining the next byte in its
// original location. Pointer bounds alone do not catch self-referential names.
func readDNSName(msg []byte, start int) (string, int, error) {
	pos, next, expanded := start, -1, 1
	visited := make(map[int]bool)
	var labels []string
	for steps := 0; steps < 256; steps++ {
		if pos < 0 || pos >= len(msg) || visited[pos] {
			return "", 0, errors.New("invalid or cyclic DNS name")
		}
		visited[pos] = true
		n := int(msg[pos])
		if n&0xc0 == 0xc0 {
			if pos+1 >= len(msg) {
				return "", 0, errors.New("truncated DNS compression pointer")
			}
			if next < 0 {
				next = pos + 2
			}
			pos = int(binary.BigEndian.Uint16(msg[pos:pos+2]) & 0x3fff)
			continue
		}
		if n&0xc0 != 0 {
			return "", 0, errors.New("invalid DNS label type")
		}
		pos++
		if n == 0 {
			if next < 0 {
				next = pos
			}
			return strings.ToLower(strings.Join(labels, ".")), next, nil
		}
		expanded += n + 1
		if n > 63 || pos+n > len(msg) || expanded > 255 {
			return "", 0, errors.New("invalid DNS name length")
		}
		label := string(msg[pos : pos+n])
		if strings.ContainsAny(label, ".\x00") {
			return "", 0, errors.New("ambiguous DNS label")
		}
		labels = append(labels, label)
		pos += n
	}
	return "", 0, errors.New("DNS compression chain is too long")
}

type dnsQuestion struct {
	name  string
	typ   uint16
	class uint16
	end   int
}

func readDNSQuestion(msg []byte) (dnsQuestion, error) {
	var q dnsQuestion
	if len(msg) < 12 || binary.BigEndian.Uint16(msg[4:6]) != 1 {
		return q, errors.New("DNS message must contain exactly one question")
	}
	name, end, err := readDNSName(msg, 12)
	if err != nil {
		return q, err
	}
	if end+4 > len(msg) {
		return q, errors.New("truncated DNS question")
	}
	return dnsQuestion{name, binary.BigEndian.Uint16(msg[end : end+2]), binary.BigEndian.Uint16(msg[end+2 : end+4]), end + 4}, nil
}

// An echoed random transaction ID is necessary but does not establish which
// name/type was answered, or that the reply is complete.
func validateDNSReply(query, reply []byte) error {
	if len(query) < 12 || len(reply) < 12 || len(reply) > 65535 ||
		binary.BigEndian.Uint16(query[:2]) != binary.BigEndian.Uint16(reply[:2]) ||
		reply[2]&0x80 == 0 || reply[2]&2 != 0 || reply[2]&0x78 != query[2]&0x78 {
		return errors.New("invalid, mismatched, or truncated DNS reply")
	}
	q, err := readDNSQuestion(query)
	if err != nil {
		return err
	}
	a, err := readDNSQuestion(reply)
	if err != nil {
		return err
	}
	if q.name != a.name || q.typ != a.typ || q.class != a.class {
		return errors.New("DNS reply did not answer the requested question")
	}
	// A matching question is not enough: even NXDOMAIN must contain every
	// resource record its header declares. Otherwise an incomplete reply can
	// be forwarded as healthy or populate the persistent address cache.
	pos := a.end
	count := int(binary.BigEndian.Uint16(reply[6:8])) + int(binary.BigEndian.Uint16(reply[8:10])) + int(binary.BigEndian.Uint16(reply[10:12]))
	for i := 0; i < count; i++ {
		_, end, err := readDNSName(reply, pos)
		if err != nil {
			return err
		}
		if end+10 > len(reply) {
			return errors.New("truncated DNS resource record header")
		}
		length := int(binary.BigEndian.Uint16(reply[end+8 : end+10]))
		pos = end + 10 + length
		if pos > len(reply) {
			return errors.New("truncated DNS resource record data")
		}
	}
	return nil
}

func parseDNSAnswerIPs(msg []byte) ([]net.IP, error) {
	if len(msg) < 12 || msg[2]&0x80 == 0 || msg[2]&2 != 0 || msg[2]&0x78 != 0 {
		return nil, errors.New("invalid or truncated DNS answer")
	}
	if code := msg[3] & 15; code != 0 {
		return nil, fmt.Errorf("DNS reply has rcode %d", code)
	}
	q, err := readDNSQuestion(msg)
	if err != nil {
		return nil, err
	}
	type addressRecord struct {
		owner string
		typ   uint16
		ip    net.IP
	}
	var addresses []addressRecord
	aliases := make(map[string]string)
	pos := q.end
	for i, count := 0, int(binary.BigEndian.Uint16(msg[6:8])); i < count; i++ {
		owner, end, err := readDNSName(msg, pos)
		if err != nil {
			return nil, err
		}
		pos = end
		if pos+10 > len(msg) {
			return nil, errors.New("truncated DNS answer record")
		}
		typ := binary.BigEndian.Uint16(msg[pos : pos+2])
		class := binary.BigEndian.Uint16(msg[pos+2 : pos+4])
		size := int(binary.BigEndian.Uint16(msg[pos+8 : pos+10]))
		pos += 10
		if pos+size > len(msg) {
			return nil, errors.New("truncated DNS record data")
		}
		if class == 1 {
			switch typ {
			case 1, 28:
				if typ == 1 && size != 4 || typ == 28 && size != 16 {
					return nil, errors.New("invalid DNS address length")
				}
				addresses = append(addresses, addressRecord{owner, typ, append(net.IP(nil), msg[pos:pos+size]...)})
			case 5:
				alias, aliasEnd, err := readDNSName(msg, pos)
				if err != nil {
					return nil, err
				}
				if aliasEnd != pos+size {
					return nil, errors.New("invalid DNS CNAME length")
				}
				if old, exists := aliases[owner]; exists && old != alias {
					return nil, errors.New("conflicting DNS CNAME records")
				}
				aliases[owner] = alias
			}
		}
		pos += size
	}
	allowed := make(map[string]bool)
	for name := q.name; ; {
		if allowed[name] {
			return nil, errors.New("cyclic DNS CNAME chain")
		}
		allowed[name] = true
		next, exists := aliases[name]
		if !exists {
			break
		}
		name = next
	}
	var ips []net.IP
	seen := make(map[string]bool)
	for _, a := range addresses {
		if q.class == 1 && a.typ == q.typ && allowed[a.owner] && !seen[a.ip.String()] {
			ips = append(ips, a.ip)
			seen[a.ip.String()] = true
		}
	}
	return ips, nil
}
