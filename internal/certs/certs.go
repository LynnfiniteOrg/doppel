package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const KeyFile = "ca-key.pem"

const (
	Before = time.Hour
	After  = 7 * 24 * time.Hour
)

const Horizon = 10 * 365 * 24 * time.Hour

type Authority struct {
	key  *ecdsa.PrivateKey
	skid []byte
	name pkix.Name
}

func Load(dir string) (*Authority, error) {
	path := filepath.Join(dir, KeyFile)
	if b, err := os.ReadFile(path); err == nil {
		return parse(b, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".ca-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		tmp.Close()
		return nil, err
	}
	if err := pem.Encode(tmp, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		if err := os.Rename(tmp.Name(), path); err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(b, path)
}

func parse(b []byte, path string) (*Authority, error) {
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s is not doppel's certificate authority key; remove it to make a new one", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s is not doppel's certificate authority key; remove it to make a new one", path)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(pub)
	return &Authority{
		key:  key,
		skid: sum[:],
		name: pkix.Name{Organization: []string{"doppel"}, CommonName: "doppel local CA " + hex.EncodeToString(sum[:6])},
	}, nil
}

func Window(clock, now time.Time) (notBefore, notAfter time.Time) {
	lo, hi := clock, now
	if hi.Before(lo) {
		lo, hi = hi, lo
	}
	return lo.Add(-Before).Truncate(time.Second), hi.Add(After).Truncate(time.Second)
}

type Root struct {
	a         *Authority
	cert      *x509.Certificate
	der       []byte
	names     []string
	notBefore time.Time
	notAfter  time.Time
	leafKey   *ecdsa.PrivateKey
	clock     func() time.Time
	now       time.Time

	mu    sync.Mutex
	cache map[string]*tls.Certificate
}

func (a *Authority) Root(names []string, clock, now time.Time) (*Root, error) {
	nb, na := Window(clock, now)
	return a.root(names, nb, na)
}

func (a *Authority) SteppingRoot(names []string, clock func() time.Time, now time.Time) (*Root, error) {
	nb, na := Window(clock(), now)
	r, err := a.root(names, nb, na.Add(Horizon))
	if err != nil {
		return nil, err
	}
	r.clock = clock
	r.now = now
	return r, nil
}

func (a *Authority) root(names []string, nb, na time.Time) (*Root, error) {
	for _, n := range names {
		if err := Valid(n); err != nil {
			return nil, err
		}
	}
	permitted := Constraints(names)
	tmpl := &x509.Certificate{
		SerialNumber:                serial(),
		Subject:                     a.name,
		NotBefore:                   nb,
		NotAfter:                    na,
		IsCA:                        true,
		BasicConstraintsValid:       true,
		MaxPathLen:                  0,
		MaxPathLenZero:              true,
		KeyUsage:                    x509.KeyUsageCertSign,
		ExtKeyUsage:                 []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		SubjectKeyId:                a.skid,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         permitted,
		PermittedEmailAddresses:     permitted,
		PermittedURIDomains:         permitted,
		ExcludedIPRanges: []*net.IPNet{
			{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &a.key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Root{a: a, cert: cert, der: der, names: slices.Clone(names), notBefore: nb, notAfter: na, leafKey: leafKey, cache: map[string]*tls.Certificate{}}, nil
}

func (r *Root) Certificate() *x509.Certificate { return r.cert }

func (r *Root) PEM() []byte { return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.der}) }

func (r *Root) Config(names []string) *tls.Config {
	var exact []string
	for _, n := range names {
		if !strings.Contains(n, "*") {
			exact = append(exact, n)
		}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			host := strings.TrimSuffix(strings.ToLower(hello.ServerName), ".")
			if host != "" && slices.ContainsFunc(names, func(p string) bool { return Match(p, host) }) {
				return r.leaf([]string{host})
			}
			if len(exact) == 0 {
				return nil, fmt.Errorf("doppel: no certificate for %q", hello.ServerName)
			}
			return r.leaf(exact)
		},
	}
}

func (r *Root) leaf(hosts []string) (*tls.Certificate, error) {
	key := strings.Join(hosts, ",")
	r.mu.Lock()
	defer r.mu.Unlock()
	notAfter := r.notAfter
	if r.clock != nil {
		at := r.clock()
		if c, ok := r.cache[key]; ok && at.Add(After/2).Before(c.Leaf.NotAfter) {
			return c, nil
		}
		wall := r.now
		if wall.IsZero() {
			wall = time.Now()
		}
		_, notAfter = Window(at, wall)
		if notAfter.After(r.notAfter) {
			notAfter = r.notAfter
		}
	} else if c, ok := r.cache[key]; ok {
		return c, nil
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: hosts[0]},
		DNSNames:              hosts,
		NotBefore:             r.notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, r.cert, &r.leafKey.PublicKey, r.a.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: r.leafKey, Leaf: leaf}
	r.cache[key] = c
	return c, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}
	return n.Add(n, big.NewInt(1))
}

func Valid(name string) error {
	labels := strings.Split(name, ".")
	if name == "" || len(name) > 253 {
		return fmt.Errorf("host %q is not a lowercase DNS name", name)
	}
	for i, l := range labels {
		if l == "*" {
			if i >= len(labels)-2 {
				return fmt.Errorf("host pattern %q must end with two literal labels", name)
			}
			continue
		}
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("host %q is not a lowercase DNS name", name)
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("host %q is not a lowercase DNS name", name)
			}
		}
	}
	return nil
}

func Match(name, host string) bool {
	if !strings.Contains(name, "*") {
		return name == host
	}
	p, h := strings.Split(name, "."), strings.Split(host, ".")
	if len(p) != len(h) {
		return false
	}
	for i := range p {
		if h[i] == "" || (p[i] != "*" && p[i] != h[i]) {
			return false
		}
	}
	return true
}

func Constraints(names []string) []string {
	var out []string
	for _, n := range names {
		if i := strings.LastIndex(n, "*."); i >= 0 {
			n = n[i+2:]
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	var kept []string
	for _, n := range out {
		if !slices.ContainsFunc(out, func(m string) bool { return strings.HasSuffix(n, "."+m) }) {
			kept = append(kept, n)
		}
	}
	return kept
}
