// MedoFront Bridge - local CA management.
//
// Domain fronting needs HTTPS interception on the browser side, which needs a
// locally trusted CA. The GUI can (a) use an existing pair, (b) generate a new
// one in one click, (c) upload a pair the user already trusts, and (d) run the
// platform's "trust this root" helper so the browser stops warning.
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// caManager owns the CA files and the currently selected pair (which can be
// the generated default or an uploaded custom pair).
type caManager struct {
	mu           sync.Mutex
	dir          string
	certOverride string
	keyOverride  string
	uploadedDir  string
	uploaded     bool

	// Last loaded state, mirrored into the GUI snapshot.
	certPEM     []byte
	cert        *x509.Certificate
	certPath    string
	keyPath     string
	notice      string
	generatedAt time.Time
}

func newCAManager(dir, certOverride, keyOverride string) *caManager {
	m := &caManager{dir: dir, certOverride: certOverride, keyOverride: keyOverride}
	if cert, _, err := m.savedUploadedCAPaths(); strings.TrimSpace(certOverride) == "" && err == nil && cert != "" {
		m.uploaded = true
		m.uploadedDir = filepath.Dir(cert)
	}
	return m
}

// certAndKeyFiles reports which pair the manager would use right now.
func (m *caManager) certAndKeyFiles() (certPath, keyPath string, explicit bool, err error) {
	certPath = strings.TrimSpace(m.certOverride)
	keyPath = strings.TrimSpace(m.keyOverride)
	explicit = certPath != ""
	if explicit {
		if keyPath == "" {
			keyPath = strings.TrimSuffix(certPath, filepath.Ext(certPath)) + ".key"
		}
		return certPath, keyPath, true, nil
	}
	uploadedCert, uploadedKey, uploadErr := m.savedUploadedCAPaths()
	if uploadErr != nil {
		return "", "", false, uploadErr
	}
	if uploadedCert != "" {
		certPath = uploadedCert
		keyPath = uploadedKey
		return certPath, keyPath, false, nil
	}
	for _, candidate := range []string{
		filepath.Join(m.dir, "medofront-ca.crt"),
		filepath.Join(m.dir, "mycert.crt"),
		filepath.Join(m.dir, "ca.crt"),
	} {
		if _, statErr := os.Stat(candidate); statErr == nil {
			certPath = candidate
			break
		} else if !os.IsNotExist(statErr) {
			return "", "", false, statErr
		}
	}
	if certPath == "" {
		certPath = filepath.Join(m.dir, "medofront-ca.crt")
	}
	keyPath = strings.TrimSuffix(certPath, filepath.Ext(certPath)) + ".key"
	return certPath, keyPath, false, nil
}

// Exists reports whether a usable pair is already on disk, without creating
// anything. The GUI uses this to decide whether to ask for a certificate.
func (m *caManager) Exists() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.existsLocked()
}

func (m *caManager) existsLocked() (bool, string) {
	certPath, keyPath, _, err := m.certAndKeyFiles()
	if err != nil {
		return false, ""
	}
	if _, err := os.Stat(certPath); err != nil {
		return false, certPath
	}
	if _, err := os.Stat(keyPath); err != nil {
		return false, certPath
	}
	return true, certPath
}

// Load reads the pair in use, creating one only when Generate was requested.
// It never silently replaces a CA the browser already trusts.
func (m *caManager) Load(allowGenerate bool) (*x509.Certificate, crypto.PrivateKey, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadLocked(allowGenerate, false)
}

// A filesystem read or another CA operation may hold the manager mutex. Let
// the listener's caller stop waiting without publishing a listener afterward.
func (m *caManager) loadContext(ctx context.Context, generateMissing bool) (*x509.Certificate, crypto.PrivateKey, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, "", err
	}
	type result struct {
		cert *x509.Certificate
		key  crypto.PrivateKey
		path string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		allowGenerate := false
		if generateMissing {
			exists, _ := m.Exists()
			allowGenerate = !exists
		}
		if err := ctx.Err(); err != nil {
			done <- result{err: err}
			return
		}
		cert, key, path, err := m.Load(allowGenerate)
		done <- result{cert, key, path, err}
	}()
	select {
	case r := <-done:
		return r.cert, r.key, r.path, r.err
	case <-ctx.Done():
		return nil, nil, "", ctx.Err()
	}
}

// Generate always creates a fresh pair (moving the old default aside), so the
// "Generate certificate" button does what it says.
func (m *caManager) Generate(commonName string) (*x509.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	certPath, keyPath, explicit, err := m.certAndKeyFiles()
	if err != nil {
		return nil, err
	}
	if explicit {
		return nil, errors.New("a custom -ca-cert is set; remove that flag to generate a CA here")
	}
	if m.uploaded {
		return nil, errors.New("an uploaded CA pair is selected; delete it first to generate a new one")
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return nil, fmt.Errorf("create CA directory: %w", err)
	}
	// Copy a complete rollback record before replacing either file. Unique
	// directories also preserve repeated rotations within the same second.
	previous := map[string][]byte{}
	for _, path := range []string{certPath, keyPath} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read previous CA for backup: %w", err)
		}
		previous[path] = data
	}
	if len(previous) > 0 {
		backup, err := os.MkdirTemp(m.dir, "ca-previous-")
		if err != nil {
			return nil, fmt.Errorf("create backup directory: %w", err)
		}
		for path, data := range previous {
			if err := os.WriteFile(filepath.Join(backup, filepath.Base(path)), data, 0600); err != nil {
				return nil, fmt.Errorf("save previous CA: %w", err)
			}
		}
		m.notice = "The previous certificate was kept in " + backup
	}
	cert, _, _, err := m.generatePairLocked(certPath, keyPath, commonName)
	if err != nil {
		for path, data := range previous {
			if restoreErr := atomicWriteFile(path, data, 0600); restoreErr != nil {
				return nil, fmt.Errorf("generation failed: %v; restore previous CA: %w", err, restoreErr)
			}
		}
		return nil, err
	}
	if cert != nil {
		m.cert = cert
		m.certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
		m.certPath, m.keyPath = certPath, keyPath
		m.generatedAt = time.Now()
	}
	log.Printf("generated a new MedoFront CA at %s", certPath)
	return cert, nil
}

func (m *caManager) loadLocked(allowGenerate bool, quiet bool) (*x509.Certificate, crypto.PrivateKey, string, error) {
	certPath, keyPath, explicit, err := m.certAndKeyFiles()
	if err != nil {
		return nil, nil, "", err
	}
	certPEM, readErr := os.ReadFile(certPath)
	if readErr == nil {
		keyPEM, err := os.ReadFile(keyPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil, "", fmt.Errorf("CA certificate %s exists but key %s is missing. Restore the key, or generate a new pair (you must re-install the certificate).", certPath, keyPath)
			}
			return nil, nil, "", fmt.Errorf("read matching CA key %s: %w", keyPath, err)
		}
		der := certPEM
		if block, _ := pem.Decode(certPEM); block != nil {
			der = block.Bytes
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, "", fmt.Errorf("parse CA certificate %s: %w", certPath, err)
		}
		if !cert.IsCA || (cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageCertSign == 0) {
			return nil, nil, "", fmt.Errorf("%s is not a CA certificate (basicConstraints CA:TRUE is required)", certPath)
		}
		if time.Now().Before(cert.NotBefore) || !time.Now().Before(cert.NotAfter) {
			return nil, nil, "", errors.New("the selected CA certificate is expired or not yet valid; select a valid pair and trust it in the browser")
		}
		key, err := parsePrivateKeyFile(keyPEM)
		if err != nil {
			return nil, nil, "", fmt.Errorf("parse CA key %s: %w", keyPath, err)
		}
		signer, ok := key.(crypto.Signer)
		if !ok {
			return nil, nil, "", errors.New("the selected CA private key cannot sign certificates")
		}
		certPub, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
		if err != nil {
			return nil, nil, "", err
		}
		keyPub, err := x509.MarshalPKIXPublicKey(signer.Public())
		if err != nil {
			return nil, nil, "", err
		}
		if !bytes.Equal(certPub, keyPub) {
			return nil, nil, "", errors.New("the CA certificate and private key do not match")
		}
		if !quiet {
			log.Printf("using CA certificate %s", certPath)
		}
		m.cert, m.certPEM, m.certPath, m.keyPath = cert, certPEM, certPath, keyPath
		return cert, key, certPath, nil
	}
	if !os.IsNotExist(readErr) {
		return nil, nil, "", readErr
	}
	if explicit {
		return nil, nil, "", fmt.Errorf("the CA certificate set with -ca-cert does not exist: %s", certPath)
	}
	if !allowGenerate {
		return nil, nil, "", fmt.Errorf("no CA certificate at %s yet; generate or upload one in the MedoFront GUI", certPath)
	}
	cert, key, signedPath, genErr := m.generatePairLocked(certPath, keyPath, "")
	if genErr != nil {
		return nil, nil, "", genErr
	}
	m.cert, m.certPEM = cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	m.certPath, m.keyPath = signedPath, keyPath
	m.generatedAt = time.Now()
	return cert, key, signedPath, nil
}

// generatePairLocked writes a new self-signed CA. An ECDSA P-256 key keeps
// generation instant (RSA-3072 took seconds, which made first start feel stuck).
func (m *caManager) generatePairLocked(certPath, keyPath, commonName string) (*x509.Certificate, crypto.PrivateKey, string, error) {
	if commonName = strings.TrimSpace(commonName); commonName == "" {
		commonName = "MedoFront Bridge Local Inspection CA"
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		return nil, nil, "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, "", err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"MedoFront Bridge"},
		},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		// MaxPathLenZero must be set with MaxPathLen: 0, otherwise Go encodes
		// "no constraint" instead of "no intermediates allowed".
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, "", err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, "", err
	}
	// Key first, certificate last: the certificate is the commit marker, so a
	// crash in between leaves only an orphan key the next run overwrites.
	if err := atomicWriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		return nil, nil, "", err
	}
	if err := atomicWriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return nil, nil, "", err
	}
	return cert, key, certPath, nil
}

func parsePrivateKeyFile(data []byte) (crypto.PrivateKey, error) {
	block, _ := pem.Decode(data)
	der := data
	if block != nil {
		der = block.Bytes
	}
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return key, nil
	}
	if key, err := x509.ParseECPrivateKey(der); err == nil {
		return key, nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return key, nil
	}
	return nil, errors.New("unsupported private key format (PKCS#8, EC or PKCS#1 PEM expected)")
}

// Import validates and selects an uploaded pair.
func (m *caManager) Import(certBytes, keyBytes []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(certBytes) == 0 || len(keyBytes) == 0 {
		return "", errors.New("select both the certificate and its matching private key")
	}
	if strings.TrimSpace(m.certOverride) != "" {
		return "", errors.New("a custom -ca-cert is set; remove that flag before uploading a CA")
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return "", fmt.Errorf("create CA directory: %w", err)
	}
	uploadDir, err := os.MkdirTemp(m.dir, "uploaded-ca-")
	if err != nil {
		return "", fmt.Errorf("create uploaded CA directory: %w", err)
	}
	_ = os.Chmod(uploadDir, 0700)
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(uploadDir)
		}
	}()
	certPath := filepath.Join(uploadDir, "medofront-ca.crt")
	keyPath := filepath.Join(uploadDir, "medofront-ca.key")
	if err := os.WriteFile(certPath, certBytes, 0600); err != nil {
		return "", fmt.Errorf("save certificate: %w", err)
	}
	if err := os.WriteFile(keyPath, keyBytes, 0600); err != nil {
		return "", fmt.Errorf("save private key: %w", err)
	}
	// Validate by loading it exactly like a start would.
	savedCert, savedKey := m.certOverride, m.keyOverride
	oldCert, oldPEM, oldCertPath, oldKeyPath := m.cert, m.certPEM, m.certPath, m.keyPath
	m.certOverride, m.keyOverride = certPath, keyPath
	cert, _, _, loadErr := m.loadLocked(false, true)
	m.certOverride, m.keyOverride = savedCert, savedKey
	m.cert, m.certPEM, m.certPath, m.keyPath = oldCert, oldPEM, oldCertPath, oldKeyPath
	if loadErr != nil {
		return "", fmt.Errorf("uploaded pair is not usable: %w", loadErr)
	}
	manifest := []byte(fmt.Sprintf("{\"directory\":%q}\n", filepath.Base(uploadDir)))
	if err := atomicWriteFile(filepath.Join(m.dir, "uploaded-ca.json"), manifest, 0600); err != nil {
		return "", fmt.Errorf("save uploaded CA selection: %w", err)
	}
	m.uploaded, m.uploadedDir = true, uploadDir
	m.certPath, m.keyPath = certPath, keyPath
	m.cert = cert
	m.certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	m.notice = "Uploaded CA pair selected."
	committed = true
	// Remove older uploads so stale private keys do not pile up.
	if entries, readErr := os.ReadDir(m.dir); readErr == nil {
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "uploaded-ca-") || entry.Name() == filepath.Base(uploadDir) {
				continue
			}
			_ = os.RemoveAll(filepath.Join(m.dir, entry.Name()))
		}
	}
	log.Printf("uploaded CA pair selected: %s", certPath)
	return certPath, nil
}

// Forget deletes the uploaded pair and goes back to the generated CA.
func (m *caManager) Forget() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	manifest := filepath.Join(m.dir, "uploaded-ca.json")
	if err := os.Remove(manifest); err != nil && !os.IsNotExist(err) {
		return err
	}
	if m.uploadedDir != "" {
		if err := os.RemoveAll(m.uploadedDir); err != nil {
			return fmt.Errorf("remove the uploaded CA private key directory: %w", err)
		}
	}
	m.uploaded, m.uploadedDir = false, ""
	m.cert, m.certPEM, m.certPath, m.keyPath, m.generatedAt = nil, nil, "", "", time.Time{}
	m.notice = "Uploaded pair removed; the generated CA will be used again."
	return nil
}

func (m *caManager) savedUploadedCAPaths() (string, string, error) {
	data, err := os.ReadFile(filepath.Join(m.dir, "uploaded-ca.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", nil
		}
		return "", "", err
	}
	var manifest struct {
		Directory string `json:"directory"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", "", fmt.Errorf("parse uploaded CA manifest: %w", err)
	}
	manifest.Directory = strings.TrimSpace(manifest.Directory)
	if manifest.Directory == "" || filepath.Base(manifest.Directory) != manifest.Directory || !strings.HasPrefix(manifest.Directory, "uploaded-ca-") {
		return "", "", errors.New("the saved uploaded-CA directory name is invalid")
	}
	dir := filepath.Join(m.dir, manifest.Directory)
	certPath := filepath.Join(dir, "medofront-ca.crt")
	keyPath := filepath.Join(dir, "medofront-ca.key")
	for _, path := range []string{certPath, keyPath} {
		if _, err := os.Stat(path); err != nil {
			return "", "", fmt.Errorf("the uploaded CA file %s is unavailable: %w", path, err)
		}
	}
	return certPath, keyPath, nil
}

// Status is what the GUI shows.
type caStatus struct {
	Exists       bool   `json:"caExists"`
	Uploaded     bool   `json:"caUploaded"`
	Path         string `json:"caPath"`
	KeyPath      string `json:"caKeyPath"`
	Fingerprint  string `json:"caFingerprint"`
	Expires      string `json:"caExpires"`
	Subject      string `json:"caSubject"`
	Notice       string `json:"caNotice"`
	InstallHint  string `json:"caInstallHint"`
	PEM          string `json:"caPem"`
	ExpiresInDay int    `json:"caExpiresInDays"`
}

func (m *caManager) Status() caStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := caStatus{
		Uploaded:    m.uploaded,
		Path:        m.certPath,
		KeyPath:     m.keyPath,
		Notice:      m.notice,
		InstallHint: installHintFor(runtime.GOOS),
	}
	exists, path := m.existsLocked()
	status.Exists = exists
	if status.Path == "" {
		status.Path = path
	}
	if m.cert != nil {
		status.Fingerprint = fingerprintOf(m.cert)
		status.Subject = m.cert.Subject.CommonName
		status.Expires = m.cert.NotAfter.Format(time.RFC3339)
		status.ExpiresInDay = int(time.Until(m.cert.NotAfter).Hours() / 24)
		status.PEM = string(m.certPEM)
		return status
	}
	// Nothing loaded yet: read what is on disk without generating anything.
	if status.Path != "" {
		if data, err := os.ReadFile(status.Path); err == nil {
			der := data
			if block, _ := pem.Decode(data); block != nil {
				der = block.Bytes
			}
			if cert, err := x509.ParseCertificate(der); err == nil {
				status.Fingerprint = fingerprintOf(cert)
				status.Subject = cert.Subject.CommonName
				status.Expires = cert.NotAfter.Format(time.RFC3339)
				status.ExpiresInDay = int(time.Until(cert.NotAfter).Hours() / 24)
				status.PEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
			}
		}
	}
	return status
}

func installHintFor(goos string) string {
	switch goos {
	case "windows":
		return "Windows: click Install certificate to trust it for your current user, or double-click the .crt and choose Current User > Trusted Root Certification Authorities."
	case "darwin":
		return "macOS: click Install certificate, then enable it in Keychain Access > System > Certificates > Trust."
	default:
		return "Linux: click Install certificate (copies into /usr/local/share/ca-certificates with sudo), or import the .crt manually into your browser."
	}
}

// Install runs the platform helper that adds the CA to the system trust store.
// It is best-effort: browsers like Firefox keep their own store and always
// need a manual import.
func (m *caManager) Install() (string, error) {
	m.mu.Lock()
	certPath, _, _, err := m.certAndKeyFiles()
	m.mu.Unlock()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(certPath); err != nil {
		return "", errors.New("there is no certificate file to install yet")
	}
	output, runErr := runTrustHelper(certPath)
	trimmed := strings.TrimSpace(output)
	if len(trimmed) > 600 {
		trimmed = trimmed[:600] + "…"
	}
	if runErr != nil {
		if trimmed != "" {
			return "", fmt.Errorf("install failed (%v): %s", runErr, trimmed)
		}
		return "", fmt.Errorf("install failed: %w — install %s manually", runErr, certPath)
	}
	log.Printf("installed the MedoFront CA into the system trust store: %s", certPath)
	return fmt.Sprintf("Certificate installed on this system. Restart your browser. Firefox and some apps keep their own store and must import %s manually.", certPath), nil
}
