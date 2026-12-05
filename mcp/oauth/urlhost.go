package oauth

import (
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// normalizeURLHost applies the host rules WHATWG URL parsing performs on a
// non-IPv6 host, so canonicalMcpServerURL keys the credential store the way
// `String(new URL(value))` does (D703).
//
// Two normalizations matter for "the same server":
//
//   - an IPv4 address written in any legacy spelling collapses to dotted quad,
//     so `2130706433`, `0x7f.0.0.1` and `0177.0.0.1` are all `127.0.0.1`;
//   - a non-ASCII host is IDNA-encoded, so `é.example.test` becomes
//     `xn--9ca.example.test`.
//
// An IPv6 literal is compressed by RFC 5952, so `[0:0:0:0:0:0:0:1]` and `[::1]`
// are one server. WHATWG writes an IPv4-mapped address with hex groups
// (`[::ffff:7f00:1]`) where netip keeps the dotted tail, so that form is
// expanded.
//
// A host that is not one of these is returned lowercased and otherwise intact.
func normalizeURLHost(host string) string {
	host = strings.ToLower(host)
	if strings.Contains(host, ":") {
		return normalizeIPv6Host(host)
	}
	if ipv4, ok := parseWHATWGIPv4(host); ok {
		return ipv4
	}
	if isAllASCII(host) {
		return host
	}
	return idnaEncodeHost(host)
}

// parseWHATWGIPv4 ports the IPv4 parser WHATWG runs on a host that ends in a
// number (url/src/host.rs:parse_ipv4). A non-numeric host, an out-of-range part
// or more than four parts reports false, leaving the host as a domain name.
func parseWHATWGIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	// A single trailing dot is allowed and ignored, as in `127.0.0.1.`.
	if len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 || len(parts) > 4 {
		return "", false
	}
	numbers := make([]uint32, 0, len(parts))
	for _, part := range parts {
		number, ok := parseIPv4Part(part)
		if !ok {
			return "", false
		}
		numbers = append(numbers, number)
	}
	// Every part except the last must fit one octet.
	for _, number := range numbers[:len(numbers)-1] {
		if number > 255 {
			return "", false
		}
	}
	// The last part fills the remaining octets.
	last := numbers[len(numbers)-1]
	maxLast := uint64(1) << (8 * (5 - len(numbers)))
	if uint64(last) >= maxLast {
		return "", false
	}
	var ipv4 [4]byte
	for index := range 4 {
		shift := 8 * (3 - index)
		if index < len(numbers)-1 {
			ipv4[index] = byte(numbers[index])
			continue
		}
		ipv4[index] = byte(uint64(last) >> shift)
	}
	address := netip.AddrFrom4(ipv4)
	return address.String(), true
}

// parseIPv4Part reads one IPv4 part: decimal, hex (`0x`), or octal (a leading
// zero), as WHATWG's parse_ipv4_number does. There is no `0o` form in that
// grammar, so `0o10` is not a number at all and the whole host stays a domain
// name; reading it as octal 8 keyed the store under a bogus address (D847).
func parseIPv4Part(part string) (uint32, bool) {
	if part == "" {
		return 0, false
	}
	base := 10
	switch {
	case len(part) >= 2 && part[0] == '0' && (part[1] == 'x' || part[1] == 'X'):
		base, part = 16, part[2:]
	case len(part) >= 2 && part[0] == '0':
		base, part = 8, part[1:]
	}
	if part == "" {
		return 0, true // "0x" and "0" both read as zero
	}
	var value uint64
	for _, char := range part {
		var digit uint64
		switch {
		case char >= '0' && char <= '9':
			digit = uint64(char - '0')
		case char >= 'a' && char <= 'f':
			digit = uint64(char-'a') + 10
		case char >= 'A' && char <= 'F':
			digit = uint64(char-'A') + 10
		default:
			return 0, false
		}
		if digit >= uint64(base) {
			return 0, false
		}
		value = value*uint64(base) + digit
		if value > 0xFFFFFFFF {
			return 0, false
		}
	}
	return uint32(value), true
}

// normalizeIPv6Host compresses an IPv6 literal the way WHATWG serialization
// does, including the hex form of an IPv4-mapped address.
func normalizeIPv6Host(host string) string {
	address, err := netip.ParseAddr(host)
	if err != nil || !address.Is6() {
		return host
	}
	if address.Is4In6() {
		// WHATWG writes a mapped address as `::ffff:` plus two hex groups for
		// the IPv4 part, where netip keeps a dotted tail.
		bytes := address.As16()
		return fmt.Sprintf("::ffff:%x:%x",
			uint16(bytes[12])<<8|uint16(bytes[13]),
			uint16(bytes[14])<<8|uint16(bytes[15]))
	}
	return address.String()
}

func isAllASCII(text string) bool {
	for index := range len(text) {
		if text[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// idnaEncodeHost converts each dot-separated label of a non-ASCII host to its
// `xn--` A-label. Already-ASCII labels pass through, so a mixed host keeps its
// plain labels.
func idnaEncodeHost(host string) string {
	labels := strings.Split(host, ".")
	for index, label := range labels {
		if isAllASCII(label) || label == "" {
			continue
		}
		labels[index] = "xn--" + ai.PunycodeEncode(label)
	}
	return strings.Join(labels, ".")
}
