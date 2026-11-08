package kubevm

import "testing"

func TestStatisticsUsesDaemonAndRedactsCredentials(t *testing.T) {
	s := &vmServer{vms: map[string]*vmController{
		"guest": {uid: "guest", memMiB: 1024, sshPrivateKey: "secret", sshPublicKey: "public"},
	}}
	stats := s.Statistics()
	if stats.Daemon.VMTotal != 1 || len(stats.VMs) != 1 || stats.VMs[0].UID != "guest" { t.Fatalf("snapshot: %+v", stats) }
	if stats.VMs[0].SSHPrivateKey != "" || stats.VMs[0].SSHPublicKey != "" { t.Fatal("statistics disclosed SSH credentials") }
}