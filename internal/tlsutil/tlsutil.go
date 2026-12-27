package tlsutil

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LoadTLSConfig builds a TLS configuration using system CAs plus any .pem/.crt
// certificates found in customCertsDir (ADR-0003).
func LoadTLSConfig(customCertsDir string, insecureSkipVerify bool) (*tls.Config, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}

	if dir := strings.TrimSpace(customCertsDir); dir != "" {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read custom certs dir %q: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".pem" && ext != ".crt" {
				continue
			}
			fullPath := filepath.Join(dir, entry.Name())
			pemData, err := os.ReadFile(fullPath)
			if err != nil {
				return nil, fmt.Errorf("read certificate %q: %w", fullPath, err)
			}
			if !pool.AppendCertsFromPEM(pemData) {
				return nil, fmt.Errorf("no valid PEM certificates found in %q", fullPath)
			}
		}
	}

	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		RootCAs:            pool,
		InsecureSkipVerify: insecureSkipVerify,
	}, nil
}
