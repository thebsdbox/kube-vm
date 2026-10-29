// Package protocol is the transport-independent builder wire format.
package protocol

import (
	"regexp"
	"strings"
)

const DefaultControlSocket = "/run/kube-vm/control.sock"
const DefaultBuilderSocket = "/run/kube-vm-builder/builder.sock"

// DefaultSocket is the builder socket used by protocol clients and servers.
const DefaultSocket = DefaultBuilderSocket
const MaxRequestBytes = 1 << 20
const MaxLogBytes = 4 << 20
const MaxArtifacts = 32

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func ValidName(name string) bool { return namePattern.MatchString(name) }

func ArtifactBase(name string) (string, bool) {
	base := strings.TrimSuffix(name, ".manifest")
	if base == name {
		base = strings.TrimSuffix(name, ".sig")
	}
	return base, ValidName(base) && !strings.HasSuffix(base, ".manifest") && !strings.HasSuffix(base, ".sig")
}

type Request struct {
	Action     string `json:"action"` // build, sign, keygen
	Name       string `json:"name,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Dockerfile string `json:"dockerfile,omitempty"` // content, never a host path
	NoCache    bool   `json:"no_cache,omitempty"`
	Replace    bool   `json:"replace,omitempty"`
	Size       string `json:"size,omitempty"`
	Sign       bool   `json:"sign,omitempty"`
}

type Event struct {
	Type      string `json:"type"` // log, result, error
	Message   string `json:"message,omitempty"`
	Name      string `json:"name,omitempty"`
	Signed    bool   `json:"signed,omitempty"`
	PublicKey string `json:"public_key,omitempty"`
}
