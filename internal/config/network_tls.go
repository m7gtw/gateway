package config

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"

	"github.com/m7gtw/gateway/internal/securefile"
)

// NetworkTLSConfig verifies operator-mounted trust material without exposing
// certificate contents, secret reference values or file-system errors.
func (n Network) TLSConfig() (*tls.Config, error) {
	c, _, err := n.tlsConfigIdentity()
	return c, err
}

func (n Network) tlsConfigIdentity() (*tls.Config, [32]byte, error) {
	identity := sha256.New()
	var empty [32]byte
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if n.CAFileEnv != "" {
		pem, err := readNetworkFile(os.Getenv(n.CAFileEnv))
		if err != nil {
			return nil, empty, networkFileError("CA", err)
		}
		identity.Write(pem)
		identity.Write([]byte{0})
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, empty, errors.New("network CA file contains no valid certificates")
		}
		c.RootCAs = pool
	}
	if n.ClientCertFileEnv != "" {
		cert, err := readNetworkFile(os.Getenv(n.ClientCertFileEnv))
		if err != nil {
			return nil, empty, networkFileError("client certificate", err)
		}
		key, err := readNetworkFile(os.Getenv(n.ClientKeyFileEnv))
		if err != nil {
			return nil, empty, networkFileError("client key", err)
		}
		identity.Write(cert)
		identity.Write([]byte{0})
		identity.Write(key)
		identity.Write([]byte{0})
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, empty, errors.New("network client certificate and key are invalid")
		}
		c.Certificates = []tls.Certificate{pair}
	}
	copy(empty[:], identity.Sum(nil))
	return c, empty, nil
}

func readNetworkFile(path string) ([]byte, error) { return securefile.Read(path, 1<<20) }

// networkFileError keeps file-system errors out of the message, but says why a
// file whose access control lets untrusted accounts change it was refused.
func networkFileError(what string, err error) error {
	if errors.Is(err, securefile.ErrUnsafe) {
		return fmt.Errorf("network %s file: %w", what, err)
	}
	if what == "CA" {
		return errors.New("network CA file cannot be read within size limit")
	}
	return errors.New("network " + what + " cannot be read within size limit")
}

// TLSConfigIdentity returns private material binding together with the same TLS capture.
func (n Network) TLSConfigIdentity() (*tls.Config, [32]byte, error) { return n.tlsConfigIdentity() }
