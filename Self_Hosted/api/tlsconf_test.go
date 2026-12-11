package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// certNow is fixedNow at whole seconds, the resolution of certificate times.
var certNow = fixedNow.Truncate(time.Second)

// testClock is a settable clock for certificate lifetimes.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logRecorder collects log lines.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (l *logRecorder) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logRecorder) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func selfSignedConfig(dir string, hostnames ...string) config {
	cfg := testConfig()
	cfg.tlsMode = tlsModeSelfSigned
	cfg.tlsDir = dir
	cfg.tlsHostnames = hostnames
	return cfg
}

func newTestCertSource(t *testing.T, cfg config, clock *testClock) (*certSource, *logRecorder) {
	t.Helper()
	logs := &logRecorder{}
	c, err := newCertSource(cfg, clock.Now, logs.logf)
	if err != nil {
		t.Fatalf("newCertSource: %v", err)
	}
	return c, logs
}

func caPool(t *testing.T, caPEM []byte) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("CA PEM did not parse")
	}
	return pool
}

func verifyLeaf(c *certSource, name string, at time.Time) error {
	leaf := c.current.Load().Leaf
	pool := x509.NewCertPool()
	pool.AddCert(c.ca)
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool, CurrentTime: at})
	return err
}

func TestParseTLSHostnamesNormalizes(t *testing.T) {
	got, err := parseTLSHostnames(" AVSM.Example.edu. ,10.0.0.5,[2001:DB8::1], ::ffff:10.0.0.6, avsm.example.edu ")
	if err != nil {
		t.Fatal(err)
	}
	if want := "avsm.example.edu,10.0.0.5,2001:db8::1,10.0.0.6"; strings.Join(got, ",") != want {
		t.Fatalf("hostnames = %v, want %s", got, want)
	}
	for _, bad := range []string{"-bad.example.edu", "bad-.example.edu", "a..b", strings.Repeat("a", 64) + ".edu", "fe80::1%eth0", "1.2.3"} {
		if _, err := parseTLSHostnames(bad); err == nil {
			t.Errorf("parseTLSHostnames(%q) accepted", bad)
		}
	}
}

func TestSelfSignedCreatesConstrainedCAAndServerCertificate(t *testing.T) {
	dir := t.TempDir()
	clock := &testClock{now: certNow}
	c, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu", "10.0.0.5"), clock)

	for _, name := range []string{"avsm.example.edu", "10.0.0.5"} {
		if err := verifyLeaf(c, name, clock.Now()); err != nil {
			t.Fatalf("server certificate does not verify for %s: %v", name, err)
		}
	}
	if err := verifyLeaf(c, "other.example.edu", clock.Now()); err == nil {
		t.Fatal("server certificate verified for a name not in TLS_HOSTNAMES")
	}
	leaf := c.current.Load().Leaf
	if got := leaf.NotAfter.Sub(clock.Now()); got != serverCertLifetime {
		t.Fatalf("server certificate lifetime = %v, want %v", got, serverCertLifetime)
	}
	if !c.ca.IsCA || !c.ca.MaxPathLenZero || !c.ca.PermittedDNSDomainsCritical {
		t.Fatal("CA must be a path-length-0, name-constrained certificate authority")
	}
	if !logs.contains("created a new certificate authority") || !logs.contains("SHA-256 fingerprint "+certFingerprint(c.ca)) {
		t.Fatalf("missing CA log lines: %v", logs.lines)
	}

	// Name constraints: even with the CA key, a certificate for another name
	// does not verify.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rogue := &x509.Certificate{
		SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "rogue"},
		NotBefore: clock.Now().Add(-time.Hour), NotAfter: clock.Now().Add(time.Hour),
		DNSNames: []string{"login.example.org"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, rogue, c.ca, &key.PublicKey, c.caKey)
	if err != nil {
		t.Fatal(err)
	}
	rogueLeaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c.ca)
	if _, err := rogueLeaf.Verify(x509.VerifyOptions{DNSName: "login.example.org", Roots: pool, CurrentTime: clock.Now()}); err == nil {
		t.Fatal("the CA's name constraints did not stop a certificate for another domain")
	}

	if runtime.GOOS != "windows" {
		for name, want := range map[string]os.FileMode{caKeyName: 0o600, serverKeyName: 0o600, caCertName: 0o644, serverCertName: 0o644} {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != want {
				t.Fatalf("%s mode = %v, want %v", name, info.Mode().Perm(), want)
			}
		}
	}
}

func TestSelfSignedIPOnlyCABlocksEveryDNSName(t *testing.T) {
	clock := &testClock{now: certNow}
	c, _ := newTestCertSource(t, selfSignedConfig(t.TempDir(), "10.0.0.5"), clock)
	if !caPermits(c.ca, []string{"10.0.0.5"}) || caPermits(c.ca, []string{"avsm.example.edu"}) || caPermits(c.ca, []string{"10.0.0.6"}) {
		t.Fatalf("unexpected constraints: dns=%v ip=%v", c.ca.PermittedDNSDomains, c.ca.PermittedIPRanges)
	}
}

func TestSelfSignedReusesStoredCertificates(t *testing.T) {
	dir := t.TempDir()
	clock := &testClock{now: certNow}
	first, _ := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	clock.Add(24 * time.Hour)
	second, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	if certFingerprint(first.ca) != certFingerprint(second.ca) {
		t.Fatal("restart replaced the CA")
	}
	if first.current.Load().Leaf.SerialNumber.Cmp(second.current.Load().Leaf.SerialNumber) != 0 {
		t.Fatal("restart replaced a valid server certificate")
	}
	if logs.contains("created a new certificate authority") {
		t.Fatal("restart logged a new CA")
	}
}

func TestSelfSignedHostnameChanges(t *testing.T) {
	dir := t.TempDir()
	clock := &testClock{now: certNow}
	first, _ := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu", "10.0.0.5"), clock)

	// Dropping a name keeps the CA (installed on test devices) and reissues
	// the server certificate.
	fewer, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	if certFingerprint(first.ca) != certFingerprint(fewer.ca) || logs.contains("created a new certificate authority") {
		t.Fatal("removing a host name replaced the CA")
	}
	if got := certNames(fewer.current.Load().Leaf); strings.Join(got, ",") != "avsm.example.edu" {
		t.Fatalf("server certificate names = %v", got)
	}

	// A subdomain of a permitted name is still covered by the CA.
	sub, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu", "dash.avsm.example.edu"), clock)
	if certFingerprint(first.ca) != certFingerprint(sub.ca) || logs.contains("created a new certificate authority") {
		t.Fatal("a subdomain of a permitted name replaced the CA")
	}

	// A name outside the constraints needs a new CA, and says so.
	more, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu", "avsm.example.org"), clock)
	if certFingerprint(first.ca) == certFingerprint(more.ca) {
		t.Fatal("a new host name outside the CA's constraints kept the CA")
	}
	if !logs.contains("cannot sign") || !logs.contains("install ca.crt") {
		t.Fatalf("missing log lines: %v", logs.lines)
	}
	if err := verifyLeaf(more, "avsm.example.org", clock.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestSelfSignedRenewsBeforeExpiry(t *testing.T) {
	dir := t.TempDir()
	clock := &testClock{now: certNow}
	c, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	original := c.current.Load().Leaf

	clock.Add(serverCertLifetime - certRenewBefore - time.Hour)
	c.refresh()
	if c.current.Load().Leaf != original {
		t.Fatal("renewed too early")
	}

	clock.Add(2 * time.Hour)
	c.refresh()
	renewed := c.current.Load().Leaf
	if renewed.SerialNumber.Cmp(original.SerialNumber) == 0 {
		t.Fatal("not renewed within 30 days of expiry")
	}
	if err := verifyLeaf(c, "avsm.example.edu", clock.Now()); err != nil {
		t.Fatalf("renewed certificate: %v", err)
	}
	if !logs.contains("renewed the self-signed server certificate") {
		t.Fatalf("missing renewal log: %v", logs.lines)
	}
	// The renewed certificate is stored, so a restart keeps it.
	restarted, _ := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	if restarted.current.Load().Leaf.SerialNumber.Cmp(renewed.SerialNumber) != 0 {
		t.Fatal("renewed certificate was not stored")
	}
}

func TestSelfSignedReplacesUnusableCA(t *testing.T) {
	dir := t.TempDir()
	clock := &testClock{now: certNow}
	first, _ := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	if err := os.WriteFile(filepath.Join(dir, caCertName), []byte("not a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, logs := newTestCertSource(t, selfSignedConfig(dir, "avsm.example.edu"), clock)
	if certFingerprint(first.ca) == certFingerprint(second.ca) || !logs.contains("unusable") {
		t.Fatal("a corrupt CA was not replaced")
	}
	if err := verifyLeaf(second, "avsm.example.edu", clock.Now()); err != nil {
		t.Fatalf("server certificate not reissued under the new CA: %v", err)
	}
}

// ---- provided mode ----

// issueTestChain writes a leaf certificate for names, signed by a fresh test
// CA, as certFile (leaf + CA when withChain) and keyFile.
func issueTestChain(t *testing.T, certFile, keyFile string, names []string, notBefore, notAfter time.Time, withChain bool) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTemplate := &x509.Certificate{
		SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "Campus Test CA"},
		NotBefore: notBefore.Add(-time.Hour), NotAfter: notAfter.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: notBefore, NotAfter: notAfter, DNSNames: names,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if withChain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := os.WriteFile(certFile, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func providedConfig(dir string, hostnames ...string) config {
	cfg := testConfig()
	cfg.tlsMode = tlsModeProvided
	cfg.tlsCertFile = filepath.Join(dir, "tls.crt")
	cfg.tlsKeyFile = filepath.Join(dir, "tls.key")
	cfg.tlsHostnames = hostnames
	return cfg
}

func TestProvidedCertificateIsCheckedAtStartup(t *testing.T) {
	dir := t.TempDir()
	cfg := providedConfig(dir, "avsm.example.edu")
	now := certNow
	cases := []struct {
		name      string
		names     []string
		from, to  time.Time
		swapKey   bool
		wantError string
	}{
		{"expired", []string{"avsm.example.edu"}, now.Add(-48 * time.Hour), now.Add(-time.Hour), false, "expired on"},
		{"not yet valid", []string{"avsm.example.edu"}, now.Add(time.Hour), now.Add(48 * time.Hour), false, "not valid until"},
		{"wrong host", []string{"other.example.edu"}, now.Add(-time.Hour), now.Add(48 * time.Hour), false, "does not cover avsm.example.edu"},
		{"mismatched key", []string{"avsm.example.edu"}, now.Add(-time.Hour), now.Add(48 * time.Hour), true, "not a matching PEM certificate and private key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issueTestChain(t, cfg.tlsCertFile, cfg.tlsKeyFile, tc.names, tc.from, tc.to, true)
			if tc.swapKey {
				other := filepath.Join(dir, "other")
				issueTestChain(t, other+".crt", other+".key", tc.names, tc.from, tc.to, true)
				data, _ := os.ReadFile(other + ".key")
				if err := os.WriteFile(cfg.tlsKeyFile, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := newCertSource(cfg, func() time.Time { return now }, (&logRecorder{}).logf)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("err = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestProvidedCertificateWarnings(t *testing.T) {
	dir := t.TempDir()
	cfg := providedConfig(dir, "avsm.example.edu")
	clock := &testClock{now: certNow}
	issueTestChain(t, cfg.tlsCertFile, cfg.tlsKeyFile, []string{"avsm.example.edu"}, certNow.Add(-time.Hour), certNow.Add(10*24*time.Hour), false)
	c, logs := newTestCertSource(t, cfg, clock)
	if !logs.contains("only the server certificate") {
		t.Fatalf("missing chain warning: %v", logs.lines)
	}
	if !logs.contains("expires on") || !logs.contains("(10 days)") {
		t.Fatalf("missing expiry warning: %v", logs.lines)
	}
	// Warnings repeat once a day, not every minute.
	logs.lines = nil
	clock.Add(time.Hour)
	c.refresh()
	if logs.contains("expires on") {
		t.Fatal("expiry warning repeated within a day")
	}
	clock.Add(24 * time.Hour)
	c.refresh()
	if !logs.contains("expires on") {
		t.Fatal("expiry warning not repeated after a day")
	}
}

func TestProvidedCertificateReloadsChangedFiles(t *testing.T) {
	dir := t.TempDir()
	cfg := providedConfig(dir, "avsm.example.edu")
	clock := &testClock{now: certNow}
	issueTestChain(t, cfg.tlsCertFile, cfg.tlsKeyFile, []string{"avsm.example.edu"}, certNow.Add(-time.Hour), certNow.Add(90*24*time.Hour), true)
	c, logs := newTestCertSource(t, cfg, clock)
	original := c.current.Load()
	if providedChainWarning(original) != "" || logs.contains("WARNING") {
		t.Fatalf("unexpected warnings for a full chain: %v", logs.lines)
	}

	touch := func(offset time.Duration) {
		at := time.Now().Add(offset)
		for _, p := range []string{cfg.tlsCertFile, cfg.tlsKeyFile} {
			if err := os.Chtimes(p, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Unchanged files are not reloaded.
	c.refresh()
	if c.current.Load() != original {
		t.Fatal("reloaded unchanged files")
	}

	// A broken replacement keeps the current certificate.
	if err := os.WriteFile(cfg.tlsKeyFile, []byte("half-written"), 0o600); err != nil {
		t.Fatal(err)
	}
	touch(time.Minute)
	c.refresh()
	if c.current.Load() != original || !logs.contains("keeping the current certificate") {
		t.Fatalf("a broken replacement was loaded or not reported: %v", logs.lines)
	}

	// A valid replacement is picked up.
	issueTestChain(t, cfg.tlsCertFile, cfg.tlsKeyFile, []string{"avsm.example.edu"}, certNow.Add(-time.Hour), certNow.Add(365*24*time.Hour), true)
	touch(2 * time.Minute)
	c.refresh()
	if c.current.Load() == original {
		t.Fatal("valid replacement not loaded")
	}
	if got := c.expiresAt(); !got.Equal(certNow.Add(365 * 24 * time.Hour).Truncate(time.Second)) {
		t.Fatalf("expiresAt = %v", got)
	}
}

// ---- served over HTTPS ----

func TestSelfSignedServesHTTP2AndCACertificate(t *testing.T) {
	dir := t.TempDir()
	cfg := selfSignedConfig(dir, "localhost", "127.0.0.1")
	certs, err := newCertSource(cfg, time.Now, (&logRecorder{}).logf)
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(cfg, &fakeStore{})
	s.setCertSource(certs)
	httpServer := newHTTPServer(cfg, s)
	httpServer.TLSConfig.GetCertificate = certs.getCertificate
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = httpServer.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = httpServer.Shutdown(context.Background()) })

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: caPool(t, certs.caPEM)},
		ForceAttemptHTTP2: true,
	}}
	base := "https://localhost:" + fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	resp, err := client.Get(base + "/health")
	if err != nil {
		t.Fatalf("GET /health with the CA installed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
		t.Fatalf("status %d over %s, want 200 over HTTP/2", resp.StatusCode, resp.Proto)
	}
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS sent in self-signed mode")
	}

	resp, err = client.Get(base + "/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != string(certs.caPEM) ||
		resp.Header.Get("Content-Type") != "application/x-x509-ca-cert" ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "avsm-ca.crt") {
		t.Fatalf("/ca.crt: %d %v", resp.StatusCode, resp.Header)
	}

	// TLS 1.1 is refused.
	old := &tls.Config{RootCAs: caPool(t, certs.caPEM), MaxVersion: tls.VersionTLS11, ServerName: "localhost"}
	if conn, err := tls.Dial("tcp", ln.Addr().String(), old); err == nil {
		conn.Close()
		t.Fatal("TLS 1.1 handshake succeeded")
	}
}

func TestCACertificateRouteOnlyInSelfSignedMode(t *testing.T) {
	rec := do(t, newTestServer(testConfig(), &fakeStore{}), http.MethodGet, "/ca.crt")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/ca.crt with TLS off = %d, want 404", rec.Code)
	}
	dir := t.TempDir()
	cfg := providedConfig(dir, "avsm.example.edu")
	issueTestChain(t, cfg.tlsCertFile, cfg.tlsKeyFile, []string{"avsm.example.edu"}, certNow.Add(-time.Hour), certNow.Add(90*24*time.Hour), true)
	certs, _ := newTestCertSource(t, cfg, &testClock{now: certNow})
	s := newTestServer(cfg, &fakeStore{})
	s.setCertSource(certs)
	if rec := do(t, s, http.MethodGet, "/ca.crt"); rec.Code != http.StatusNotFound {
		t.Fatalf("/ca.crt with a provided certificate = %d, want 404", rec.Code)
	}
	rec = do(t, s, http.MethodGet, "/api/v1/info", withToken(testToken))
	if want := `"tls":{"mode":"provided","expires_at":"` + newAPITime(certs.expiresAt()).Format(apiTimeLayout) + `"}`; !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("info lacks %s: %s", want, rec.Body.String())
	}
}
