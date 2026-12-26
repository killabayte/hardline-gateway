// Package bitbuckettest runs a local stand-in for api.bitbucket.org in
// tests. The client under test keeps its real origin: the fixture only takes
// the place of the network, with a certificate for that name which a
// certificate authority of the test has signed.
package bitbuckettest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
)

// Request is what the fixture saw of one request.
type Request struct {
	Method        string
	Host          string // the Host header
	ServerName    string // the name asked for in the TLS handshake
	URI           string // the request target as it was sent
	Authorization string
	Header        http.Header
	Body          string
}

// Fixture is a running stand-in.
type Fixture struct {
	Network bitbucket.Network

	mu       sync.Mutex
	requests []Request
	dials    []string
}

// Start runs a stand-in that serves the handler over TLS as name, until the
// test ends.
func Start(t testing.TB, name string, handler http.Handler) *Fixture {
	t.Helper()
	authority, pool := newAuthority(t)
	f := &Fixture{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The handler gets the body as it came.
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		seen := Request{Body: string(body), Method: r.Method, Host: r.Host, URI: r.RequestURI, Authorization: r.Header.Get("Authorization"), Header: r.Header.Clone()}
		if r.TLS != nil {
			seen.ServerName = r.TLS.ServerName
		}
		f.mu.Lock()
		f.requests = append(f.requests, seen)
		f.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{authority.issue(t, name)}}
	server.StartTLS()
	t.Cleanup(server.Close)

	address := server.Listener.Addr().String()
	f.Network = bitbucket.Network{
		Roots: pool,
		// Every connection ends at the fixture. The address that the client
		// wanted is recorded: it shows where a release would have connected.
		Dial: func(ctx context.Context, network, wanted string) (net.Conn, error) {
			f.mu.Lock()
			f.dials = append(f.dials, wanted)
			f.mu.Unlock()
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
		},
	}
	return f
}

// Requests returns the requests that arrived, in order.
func (f *Fixture) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// Dials returns the addresses that the client connected to, in order.
func (f *Fixture) Dials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dials...)
}

// Untrusted returns the network of the fixture with certificate authorities
// that did not sign its certificate.
func (f *Fixture) Untrusted(t testing.TB) bitbucket.Network {
	_, pool := newAuthority(t)
	return bitbucket.Network{Dial: f.Network.Dial, Roots: pool}
}

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t testing.TB) (*authority, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Hardline test authority"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &authority{cert: cert, key: key}, pool
}

func (a *authority) issue(t testing.TB, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
