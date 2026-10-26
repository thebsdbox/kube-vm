package config

import (
	"crypto/tls"
	"errors"
)

// ServerTLS rejects incomplete or mismatched pairs before listeners are opened.
func ServerTLS(cert, key string) (*tls.Config, error) {
	if cert == "" && key == "" {
		return nil, nil
	}
	if cert == "" || key == "" {
		return nil, errors.New("both TLS certificate and key are required")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, errors.New("cannot load TLS certificate/key pair")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}, nil
}
