package main

// Built-in TLS. TLS_MODE selects one of three modes:
//
//   - self-signed: on first start, generate a private certificate authority
//     and a server certificate for TLS_HOSTNAMES in TLS_DIR (a Docker volume).
//     The server certificate renews itself 30 days before it expires. The CA
//     is served at /ca.crt so testers can install it. The CA carries name
//     constraints, so even its private key can only issue certificates for
//     the configured names.
//   - provided: load TLS_CERT_FILE (full chain) and TLS_KEY_FILE, for example
//     from a campus CA. Changed files are picked up within a minute.
//   - off: plain HTTP, for a TLS-terminating reverse proxy.
//
// HSTS is sent only in provided mode: in self-signed mode it would make a
// browser's certificate warning impossible to click through.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	tlsModeOff        = "off"
	tlsModeSelfSigned = "self-signed"
	tlsModeProvided   = "provided"

	defaultTLSDir      = "/var/lib/avsm-api/tls"
	defaultTLSCertFile = "/tls/tls.crt"
	defaultTLSKeyFile  = "/tls/tls.key"
	maxTLSHostnames    = 32

	caCertName     = "ca.crt"
	caKeyName      = "ca.key"
	serverCertName = "server.crt"
	serverKeyName  = "server.key"

	caLifetime = 10 * 365 * 24 * time.Hour
	// 397 days is the longest lifetime browsers accept for a server
	// certificate; Apple platforms enforce it for private CAs too.
	serverCertLifetime = 397 * 24 * time.Hour
	certRenewBefore    = 30 * 24 * time.Hour
	certBackdate       = time.Hour
	tlsCheckInterval   = time.Minute
	expiryWarningEvery = 24 * time.Hour
)

// parseTLSHostnames validates the comma-separated TLS_HOSTNAMES list of DNS
// names and IP addresses. Names are lower-cased and de-duplicated.
func parseTLSHostnames(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxTLSHostnames {
		return nil, fmt.Errorf("TLS_HOSTNAMES may list at most %d names", maxTLSHostnames)
	}
	seen := make(map[string]struct{}, len(parts))
	names := make([]string, 0, len(parts))
	for i, part := range parts {
		name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(part)), ".")
		position := i + 1
		if name == "" {
			return nil, fmt.Errorf("TLS_HOSTNAMES entry %d is empty (remove extra commas)", position)
		}
		if addr, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
			if addr.Zone() != "" {
				return nil, fmt.Errorf("TLS_HOSTNAMES entry %d must not include an IPv6 zone", position)
			}
			name = addr.Unmap().String()
		} else if !isDNSName(name) {
			return nil, fmt.Errorf("TLS_HOSTNAMES entry %d must be a host name (such as avsm.example.edu) or an IP address; wildcards are not supported", position)
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names, nil
}

// isDNSName reports whether name is a lower-case DNS host name.
func isDNSName(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	// A name of digits and dots is a malformed IP address, not a host name.
	return strings.Trim(name, "0123456789.") != ""
}

// certSource holds the certificate the server presents and keeps it current.
type certSource struct {
	mode      string
	hostnames []string
	now       func() time.Time
	logf      func(format string, args ...any)

	current atomic.Pointer[tls.Certificate]

	mu sync.Mutex // serializes refresh

	// Self-signed mode.
	dir   string
	ca    *x509.Certificate
	caKey crypto.Signer
	caPEM []byte

	// Provided mode.
	certFile, keyFile string
	fileStamp         string
	lastWarning       time.Time
}

// newCertSource prepares the certificate for cfg. It returns nil in off mode.
func newCertSource(cfg config, now func() time.Time, logf func(string, ...any)) (*certSource, error) {
	c := &certSource{
		mode:      cfg.tlsMode,
		hostnames: cfg.tlsHostnames,
		now:       now,
		logf:      logf,
		dir:       cfg.tlsDir,
		certFile:  cfg.tlsCertFile,
		keyFile:   cfg.tlsKeyFile,
	}
	switch cfg.tlsMode {
	case tlsModeSelfSigned:
		if err := c.loadSelfSigned(); err != nil {
			return nil, err
		}
	case tlsModeProvided:
		stamp, err := fileStamp(c.certFile, c.keyFile)
		if err != nil {
			return nil, err
		}
		cert, err := loadProvidedCertificate(c.certFile, c.keyFile, c.hostnames, now())
		if err != nil {
			return nil, err
		}
		c.fileStamp = stamp
		c.current.Store(cert)
		c.logProvided(cert)
	default:
		return nil, nil
	}
	return c, nil
}

func (c *certSource) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if cert := c.current.Load(); cert != nil {
		return cert, nil
	}
	return nil, errors.New("no certificate loaded")
}

// expiresAt is when the presented certificate expires.
func (c *certSource) expiresAt() time.Time {
	if cert := c.current.Load(); cert != nil && cert.Leaf != nil {
		return cert.Leaf.NotAfter
	}
	return time.Time{}
}

// run refreshes the certificate every minute until ctx ends.
func (c *certSource) run(ctx context.Context) {
	ticker := time.NewTicker(tlsCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.refresh()
		}
	}
}

// refresh renews a self-signed certificate that is due, or reloads provided
// files that changed. A failure keeps the current certificate.
func (c *certSource) refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.mode {
	case tlsModeSelfSigned:
		cert := c.current.Load()
		if cert != nil && cert.Leaf != nil && c.now().Before(cert.Leaf.NotAfter.Add(-certRenewBefore)) {
			return
		}
		if err := c.issueServerCertificate(); err != nil {
			c.logf("avsm-api: TLS: could not renew the self-signed server certificate, keeping the current one: %v", err)
			return
		}
		c.logf("avsm-api: TLS: renewed the self-signed server certificate (expires %s)", c.expiresAt().UTC().Format(time.RFC3339))
	case tlsModeProvided:
		stamp, err := fileStamp(c.certFile, c.keyFile)
		if err == nil && stamp != c.fileStamp {
			c.fileStamp = stamp
			cert, err := loadProvidedCertificate(c.certFile, c.keyFile, c.hostnames, c.now())
			if err != nil {
				c.logf("avsm-api: TLS: the changed certificate files were not loaded, keeping the current certificate: %v", err)
			} else {
				c.current.Store(cert)
				c.lastWarning = time.Time{}
				c.logProvided(cert)
			}
		} else if err != nil {
			c.logf("avsm-api: TLS: cannot read the certificate files, keeping the current certificate: %v", err)
		}
		if cert := c.current.Load(); cert != nil && c.now().Sub(c.lastWarning) >= expiryWarningEvery {
			c.warnAboutProvided(cert)
		}
	}
}

// logProvided reports a newly loaded certificate and anything to fix.
func (c *certSource) logProvided(cert *tls.Certificate) {
	c.logf("avsm-api: TLS: loaded the certificate from TLS_CERT_FILE (expires %s)", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	if warning := providedChainWarning(cert); warning != "" {
		c.logf("avsm-api: TLS: WARNING: %s", warning)
	}
	c.warnAboutProvided(cert)
}

// warnAboutProvided logs when the provided certificate expires soon. Caller
// holds c.mu or is the constructor.
func (c *certSource) warnAboutProvided(cert *tls.Certificate) {
	left := cert.Leaf.NotAfter.Sub(c.now())
	switch {
	case left <= 0:
		c.logf("avsm-api: TLS: WARNING: the certificate in TLS_CERT_FILE expired on %s; replace it", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	case left < certRenewBefore:
		c.logf("avsm-api: TLS: WARNING: the certificate in TLS_CERT_FILE expires on %s (%d days); replace it", cert.Leaf.NotAfter.UTC().Format(time.RFC3339), int(left.Hours()/24))
	default:
		return
	}
	c.lastWarning = c.now()
}

// ---- provided mode ----

// fileStamp changes whenever either file is replaced or rewritten.
func fileStamp(paths ...string) (string, error) {
	var b strings.Builder
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("cannot read %s", filepath.Base(path))
		}
		fmt.Fprintf(&b, "%d/%d;", info.ModTime().UnixNano(), info.Size())
	}
	return b.String(), nil
}

// loadProvidedCertificate loads and checks a certificate and key: the key
// must match, the certificate must be valid now and cover every host name.
func loadProvidedCertificate(certFile, keyFile string, hostnames []string, now time.Time) (*tls.Certificate, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, errors.New("TLS_CERT_FILE cannot be read (it must be readable by UID 65532)")
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, errors.New("TLS_KEY_FILE cannot be read (it must be readable by UID 65532)")
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("TLS_CERT_FILE and TLS_KEY_FILE are not a matching PEM certificate and private key: %w", err)
	}
	leaf := cert.Leaf
	if leaf == nil {
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, fmt.Errorf("TLS_CERT_FILE: %w", err)
		}
		cert.Leaf = leaf
	}
	if now.Before(leaf.NotBefore) {
		return nil, fmt.Errorf("the certificate in TLS_CERT_FILE is not valid until %s", leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	if !now.Before(leaf.NotAfter) {
		return nil, fmt.Errorf("the certificate in TLS_CERT_FILE expired on %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	for _, name := range hostnames {
		if err := leaf.VerifyHostname(name); err != nil {
			return nil, fmt.Errorf("the certificate in TLS_CERT_FILE does not cover %s from TLS_HOSTNAMES", name)
		}
	}
	return &cert, nil
}

// providedChainWarning explains a certificate file that most likely lacks
// its intermediate certificates, or returns "".
func providedChainWarning(cert *tls.Certificate) string {
	leaf := cert.Leaf
	if len(cert.Certificate) == 1 && !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return "TLS_CERT_FILE holds only the server certificate; append the intermediate certificates from your CA (full chain) or some clients will not trust it"
	}
	return ""
}

// ---- self-signed mode ----

// loadSelfSigned loads the CA and server certificate from TLS_DIR, creating
// or replacing whatever is missing, invalid, due for renewal, or does not
// cover TLS_HOSTNAMES.
func (c *certSource) loadSelfSigned() error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return fmt.Errorf("TLS_DIR cannot be created: %w", err)
	}
	ca, caKey, caPEM, err := readCA(c.dir)
	now := c.now()
	switch {
	case err != nil:
		if !errors.Is(err, os.ErrNotExist) {
			c.logf("avsm-api: TLS: the stored certificate authority is unusable (%v); creating a new one", err)
		}
		ca = nil
	case !now.Before(ca.NotAfter.Add(-certRenewBefore)):
		c.logf("avsm-api: TLS: the certificate authority expires on %s; creating a new one", ca.NotAfter.UTC().Format(time.RFC3339))
		ca = nil
	case !caPermits(ca, c.hostnames):
		c.logf("avsm-api: TLS: TLS_HOSTNAMES lists names the certificate authority cannot sign; creating a new one")
		ca = nil
	}
	if ca == nil {
		if ca, caKey, caPEM, err = createCA(c.dir, c.hostnames, now); err != nil {
			return err
		}
		c.logf("avsm-api: TLS: created a new certificate authority; install ca.crt (served at /ca.crt) on every test device again")
	}
	c.ca, c.caKey, c.caPEM = ca, caKey, caPEM
	c.logf("avsm-api: TLS: self-signed certificate authority SHA-256 fingerprint %s (download it from /ca.crt)", certFingerprint(ca))

	if cert, err := c.readServerCertificate(); err == nil {
		c.current.Store(cert)
		return nil
	}
	return c.issueServerCertificate()
}

// readServerCertificate returns the stored server certificate if it is
// signed by the current CA, names exactly TLS_HOSTNAMES and is not due.
func (c *certSource) readServerCertificate() (*tls.Certificate, error) {
	certPEM, err := os.ReadFile(filepath.Join(c.dir, serverCertName))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(c.dir, serverKeyName))
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	cert.Leaf = leaf
	switch {
	case leaf.CheckSignatureFrom(c.ca) != nil:
		return nil, errors.New("not signed by the current CA")
	case !c.now().Before(leaf.NotAfter.Add(-certRenewBefore)):
		return nil, errors.New("due for renewal")
	case !sameNames(certNames(leaf), c.hostnames):
		return nil, errors.New("names differ from TLS_HOSTNAMES")
	}
	return &cert, nil
}

// issueServerCertificate signs a new server certificate, stores it and
// starts presenting it.
func (c *certSource) issueServerCertificate() error {
	now := c.now()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	notAfter := now.Add(serverCertLifetime)
	if notAfter.After(c.ca.NotAfter) {
		notAfter = c.ca.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber: randomSerial(),
		// Not a host name, so no client treats it as one.
		Subject:     pkix.Name{CommonName: "AVSM API server"},
		NotBefore:   now.Add(-certBackdate),
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, name := range c.hostnames {
		if ip := net.ParseIP(name); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, c.ca, &key.PublicKey, c.caKey)
	if err != nil {
		return fmt.Errorf("could not sign the server certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := writeFileAtomic(filepath.Join(c.dir, serverKeyName), keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(c.dir, serverCertName), certPEM, 0o644); err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	c.current.Store(&tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf})
	return nil
}

func readCA(dir string) (*x509.Certificate, crypto.Signer, []byte, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, caCertName))
	if err != nil {
		return nil, nil, nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, caKeyName))
	if err != nil {
		return nil, nil, nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, nil, nil, err
	}
	ca, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, nil, nil, err
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok || !ca.IsCA {
		return nil, nil, nil, errors.New("not a certificate authority")
	}
	return ca, signer, certPEM, nil
}

// createCA makes a CA whose name constraints permit only hostnames. A name
// type with no entries is limited to a reserved value (the ".invalid" domain,
// the unspecified addresses) so it cannot be used at all.
func createCA(dir string, hostnames []string, now time.Time) (*x509.Certificate, crypto.Signer, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	var dnsNames []string
	var ipRanges []*net.IPNet
	for _, name := range hostnames {
		if addr, err := netip.ParseAddr(name); err == nil {
			addr = addr.Unmap()
			ipRanges = append(ipRanges, &net.IPNet{IP: addr.AsSlice(), Mask: net.CIDRMask(addr.BitLen(), addr.BitLen())})
		} else {
			dnsNames = append(dnsNames, name)
		}
	}
	if len(dnsNames) == 0 {
		dnsNames = []string{"invalid"}
	}
	if len(ipRanges) == 0 {
		ipRanges = []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(32, 32)},
			{IP: net.IPv6unspecified, Mask: net.CIDRMask(128, 128)},
		}
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, nil, nil, err
	}
	keyID := sha256.Sum256(publicDER)
	template := &x509.Certificate{
		SerialNumber:                randomSerial(),
		Subject:                     pkix.Name{CommonName: fmt.Sprintf("AVSM self-signed CA %X", keyID[:4]), Organization: []string{"AV System Metrics (testing)"}},
		NotBefore:                   now.Add(-certBackdate),
		NotAfter:                    now.Add(caLifetime),
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		SubjectKeyId:                keyID[:20],
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         dnsNames,
		PermittedIPRanges:           ipRanges,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("could not create the certificate authority: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writeFileAtomic(filepath.Join(dir, caKeyName), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, nil, nil, err
	}
	if err := writeFileAtomic(filepath.Join(dir, caCertName), certPEM, 0o644); err != nil {
		return nil, nil, nil, err
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	return ca, key, certPEM, nil
}

// caPermits reports whether ca's name constraints allow every host name.
func caPermits(ca *x509.Certificate, hostnames []string) bool {
	for _, name := range hostnames {
		if addr, err := netip.ParseAddr(name); err == nil {
			ip := net.IP(addr.AsSlice())
			ok := false
			for _, r := range ca.PermittedIPRanges {
				if len(r.IP) == len(ip) && r.Contains(ip) {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
			continue
		}
		ok := false
		for _, domain := range ca.PermittedDNSDomains {
			domain = strings.ToLower(strings.TrimPrefix(domain, "."))
			if name == domain || strings.HasSuffix(name, "."+domain) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func certNames(leaf *x509.Certificate) []string {
	names := append([]string(nil), leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		if addr, ok := netip.AddrFromSlice(ip); ok {
			names = append(names, addr.Unmap().String())
		}
	}
	return names
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]struct{}, len(a))
	for _, name := range a {
		set[name] = struct{}{}
	}
	for _, name := range b {
		if _, ok := set[name]; !ok {
			return false
		}
	}
	return true
}

func certFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	hexes := make([]string, len(sum))
	for i, b := range sum {
		hexes[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(hexes, ":")
}

func randomSerial() *big.Int {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return serial.Add(serial, big.NewInt(1))
}

// writeFileAtomic replaces path so a reader never sees a partial file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("cannot write to TLS_DIR: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after the rename
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
