package ssrfguard

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestValidateMailTargetPort(t *testing.T) {
	cases := []struct {
		name           string
		proto          MailProtocol
		port           int
		allowPrivateIP bool
		wantBlocked    bool
	}{
		{"imap 993 public", MailProtocolIMAP, 993, false, false},
		{"imap 143 public", MailProtocolIMAP, 143, false, false},
		{"smtp 465 public", MailProtocolSMTP, 465, false, false},
		{"smtp 587 public", MailProtocolSMTP, 587, false, false},
		{"smtp 994 public", MailProtocolSMTP, 994, false, false},
		{"smtp 25 public blocked", MailProtocolSMTP, 25, false, true},
		{"smtp 25 private STILL blocked", MailProtocolSMTP, 25, true, true},
		{"imap 25 private STILL blocked", MailProtocolIMAP, 25, true, true},
		{"public custom high port blocked", MailProtocolIMAP, 1143, false, true},
		{"private custom high port allowed", MailProtocolIMAP, 1143, true, false},
		{"private custom smtp port allowed", MailProtocolSMTP, 1025, true, false},
		{"private redis 6379 blocked", MailProtocolIMAP, 6379, true, true},
		{"private postgres 5432 blocked", MailProtocolSMTP, 5432, true, true},
		{"private mysql 3306 blocked", MailProtocolSMTP, 3306, true, true},
		{"private docker 2375 blocked", MailProtocolIMAP, 2375, true, true},
		{"private privileged port 80 blocked", MailProtocolIMAP, 80, true, true},
		{"zero port blocked", MailProtocolIMAP, 0, true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMailTargetPort(tc.proto, tc.port, tc.allowPrivateIP)
			gotBlocked := errors.Is(err, ErrSSRFBlocked)
			if gotBlocked != tc.wantBlocked {
				t.Fatalf("ValidateMailTargetPort(%s, %d, private=%v) err=%v, wantBlocked=%v",
					tc.proto, tc.port, tc.allowPrivateIP, err, tc.wantBlocked)
			}
		})
	}
}

func TestP21_MailHostStaticBlocklistAndNonCanonicalIPv4(t *testing.T) {
	blockedHosts := []string{
		"localhost",
		"localhost.localdomain",
		"ip6-localhost",
		"ip6-loopback",
		"metadata.google.internal",
		"instance-data",
		"2130706433",     // decimal 127.0.0.1
		"0x7f000001",     // hex 127.0.0.1
		"0177.0.0.1",     // octal 127.0.0.1
		"127.1",          // shorthand 127.0.0.1
	}
	for _, h := range blockedHosts {
		if _, err := normalizeMailHost(h); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("normalizeMailHost(%q) = %v, want ErrSSRFBlocked", h, err)
		}
	}
}

func TestIsMailBlockedIP_Matrix(t *testing.T) {
	strictPolicy := DefaultOutboundPolicy()
	proxyPolicy, err := NewOutboundPolicy(protocol.OutboundSSRFModeTransparentProxy, "198.18.0.0/15")
	if err != nil {
		t.Fatalf("NewOutboundPolicy: %v", err)
	}

	cases := []struct {
		name           string
		ip             string
		allowPrivateIP bool
		policy         OutboundPolicy
		isLiteral      bool
		wantBlocked    bool
	}{
		// Loopback MUST ALWAYS be blocked even when allowPrivateIP=true
		{"ipv4 loopback public", "127.0.0.1", false, strictPolicy, false, true},
		{"ipv4 loopback private STILL blocked", "127.0.0.1", true, strictPolicy, false, true},
		{"ipv4 loopback 127.0.0.2 private STILL blocked", "127.0.0.2", true, strictPolicy, false, true},
		{"ipv6 loopback public", "::1", false, strictPolicy, false, true},
		{"ipv6 loopback private STILL blocked", "::1", true, strictPolicy, false, true},
		{"ipv4-mapped ipv6 loopback private STILL blocked", "::ffff:127.0.0.1", true, strictPolicy, false, true},

		// Cloud metadata & link-local MUST ALWAYS be blocked
		{"aws metadata private STILL blocked", "169.254.169.254", true, strictPolicy, false, true},
		{"ipv4-mapped aws metadata private STILL blocked", "::ffff:169.254.169.254", true, strictPolicy, false, true},
		{"aliyun metadata private STILL blocked", "100.100.100.200", true, strictPolicy, false, true},
		{"aws ipv6 metadata private STILL blocked", "fd00:ec2::254", true, strictPolicy, false, true},
		{"gcp ipv6 metadata private STILL blocked", "fd20:ce::254", true, strictPolicy, false, true},
		{"ipv6 link-local private STILL blocked", "fe80::1", true, strictPolicy, false, true},
		{"unspecified ipv4", "0.0.0.0", true, strictPolicy, false, true},
		{"unspecified ipv6", "::", true, strictPolicy, false, true},

		// RFC1918 & IPv6 ULA: blocked when allowPrivateIP=false, allowed when allowPrivateIP=true
		{"rfc1918 10.x public blocked", "10.0.0.5", false, strictPolicy, false, true},
		{"rfc1918 10.x private allowed", "10.0.0.5", true, strictPolicy, false, false},
		{"rfc1918 192.168.x public blocked", "192.168.1.10", false, strictPolicy, false, true},
		{"rfc1918 192.168.x private allowed", "192.168.1.10", true, strictPolicy, false, false},
		{"rfc1918 172.16.x public blocked", "172.16.0.9", false, strictPolicy, false, true},
		{"rfc1918 172.16.x private allowed", "172.16.0.9", true, strictPolicy, false, false},
		{"ipv6 ula public blocked", "fc00::1", false, strictPolicy, false, true},
		{"ipv6 ula private allowed", "fc00::1", true, strictPolicy, false, false},
		{"ipv4-mapped rfc1918 private allowed", "::ffff:10.0.0.8", true, strictPolicy, false, false},
		{"ipv4-mapped rfc1918 public blocked", "::ffff:10.0.0.8", false, strictPolicy, false, true},

		// IETF documentation & reserved ranges MUST ALWAYS be blocked (P2-1)
		{"ietf test-net-1 blocked", "192.0.2.1", true, strictPolicy, false, true},
		{"ietf test-net-2 blocked", "198.51.100.42", true, strictPolicy, false, true},
		{"ietf test-net-3 blocked", "203.0.113.7", true, strictPolicy, false, true},
		{"ietf ipv6 doc blocked", "2001:db8::1", true, strictPolicy, false, true},
		{"ietf protocol assignments blocked", "192.0.0.1", true, strictPolicy, false, true},

		// Public IPs allowed
		{"public ipv4 allowed", "93.184.216.34", false, strictPolicy, false, false},
		{"public ipv6 allowed", "2606:2800:220:1:248:1893:25c8:1946", false, strictPolicy, false, false},

		// Fake-IP under strict vs transparent_proxy
		{"fakeip strict blocked", "198.18.0.5", false, strictPolicy, false, true},
		{"fakeip proxy domain allowed", "198.18.0.5", false, proxyPolicy, false, false},
		{"fakeip proxy literal IP STILL blocked", "198.18.0.5", false, proxyPolicy, true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := netip.MustParseAddr(tc.ip)
			err := IsMailBlockedIP(addr, tc.allowPrivateIP, tc.policy, tc.isLiteral)
			gotBlocked := errors.Is(err, ErrSSRFBlocked)
			if gotBlocked != tc.wantBlocked {
				t.Fatalf("IsMailBlockedIP(%s, private=%v, literal=%v) err=%v, wantBlocked=%v",
					tc.ip, tc.allowPrivateIP, tc.isLiteral, err, tc.wantBlocked)
			}
		})
	}
}

func TestDialSafeTCP_DNSRebindingAndPinning(t *testing.T) {
	// Simulate DNS rebinding: first resolution returns public IP, second resolution would return 127.0.0.1.
	// DialSafeTCP MUST resolve only ONCE and dial the pinned IP directly.
	var resolveCalls atomic.Int32
	resolver := func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		n := resolveCalls.Add(1)
		if n == 1 {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}

	var dialedAddr string
	clientPipe, serverPipe := net.Pipe()
	defer serverPipe.Close()

	conn, canonHost, err := DialSafeTCP(context.Background(), "imap.example.com", 993, TCPDialOptions{
		Protocol: MailProtocolIMAP,
		Resolver: resolver,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialedAddr = addr
			return clientPipe, nil
		},
	})
	if err != nil {
		t.Fatalf("DialSafeTCP unexpected error: %v", err)
	}
	defer conn.Close()

	if resolveCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 DNS lookup (no TOCTOU re-resolve), got %d", resolveCalls.Load())
	}
	if dialedAddr != "93.184.216.34:993" {
		t.Fatalf("expected pinned IP dial 93.184.216.34:993, got %s", dialedAddr)
	}
	if canonHost != "imap.example.com" {
		t.Fatalf("expected canonHost imap.example.com, got %s", canonHost)
	}
}

func TestDialSafeTCP_BlocksDualRecordPoisoning(t *testing.T) {
	// If DNS returns both a public IP and a loopback/metadata IP, DialSafeTCP must block before dialing.
	dialCalled := false
	_, _, err := DialSafeTCP(context.Background(), "evil.example.com", 993, TCPDialOptions{
		Protocol:       MailProtocolIMAP,
		AllowPrivateIP: true,
		Resolver: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("127.0.0.1"),
			}, nil
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalled = true
			return nil, errors.New("should not dial")
		},
	})
	if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for dual-record loopback poisoning, got %v", err)
	}
	if dialCalled {
		t.Fatalf("DialContext must not be called when any resolved IP is blocked")
	}
}

func TestDialSafeTLS_VerifiesOriginalHostnameSNI(t *testing.T) {
	// Generate a self-signed cert valid ONLY for "mail.corp.test"
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mail.corp.test"},
		DNSNames:     []string{"mail.corp.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	serverTLS := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}

	// Verify matching hostname succeeds while dialing pinned public IP
	c1, s1 := net.Pipe()
	var gotSNI string
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv := tls.Server(s1, &tls.Config{
			Certificates: []tls.Certificate{serverTLS},
			GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
				gotSNI = chi.ServerName
				return nil, nil
			},
		})
		_ = srv.Handshake()
		_ = srv.Close()
	}()

	conn, err := DialSafeTLS(context.Background(), "mail.corp.test", 993, TCPDialOptions{
		Protocol: MailProtocolIMAP,
		Resolver: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return c1, nil
		},
		TLSConfig: &tls.Config{RootCAs: pool},
	})
	if err != nil {
		t.Fatalf("DialSafeTLS matching SNI failed: %v", err)
	}
	_ = conn.Close()
	<-done
	if gotSNI != "mail.corp.test" {
		t.Fatalf("expected SNI mail.corp.test, got %q", gotSNI)
	}

	// Verify mismatched hostname FAILS certificate check (InsecureSkipVerify is always forced false)
	c2, s2 := net.Pipe()
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		srv := tls.Server(s2, &tls.Config{Certificates: []tls.Certificate{serverTLS}})
		_ = srv.Handshake()
		_ = srv.Close()
	}()
	_, err = DialSafeTLS(context.Background(), "wrong.corp.test", 993, TCPDialOptions{
		Protocol: MailProtocolIMAP,
		Resolver: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return c2, nil
		},
		TLSConfig: &tls.Config{RootCAs: pool, InsecureSkipVerify: true}, // Must be overridden to false
	})
	if err == nil {
		t.Fatalf("expected TLS verification error for mismatched hostname")
	}
	<-done2
}
