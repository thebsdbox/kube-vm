//go:build !linux

package egress

import (
	"errors"
	"log/slog"
)

type firewall struct{}

func firewallSupported() error { return errors.New("egress filtering requires Linux") }

func newFirewall(Config, listenPorts, Runner, *slog.Logger) *firewall { return &firewall{} }

func (*firewall) active() bool   { return false }
func (*firewall) install() error { return firewallSupported() }
func (*firewall) remove() error  { return nil }
