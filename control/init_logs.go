package control

import (
	"errors"
	"math"

	"kube-vm/pkg/guestlog"
)

// InitLogHandler returns kube-vm-init records a guest sent over vsock. It is
// optional so older or single-VM handlers remain compatible.
type InitLogHandler interface {
	InitLogs(uid string, after uint64) (guestlog.Snapshot, error)
}

// InitLogsAfter reads the optional non-negative integer "after" cursor.
func InitLogsAfter(payload map[string]any) (uint64, error) {
	raw, ok := payload["after"]
	if !ok || raw == nil {
		return 0, nil
	}
	value, ok := raw.(float64)
	// JSON numbers above 2^53 cannot be represented exactly.
	if !ok || math.IsNaN(value) || value < 0 || value > 1<<53 || math.Trunc(value) != value {
		return 0, errors.New("init-logs after must be a non-negative integer")
	}
	return uint64(value), nil
}

func handleInitLogs(uid string, payload map[string]any, handler Handler) Response {
	if uid == "" {
		return Response{Error: "init-logs action requires a uid"}
	}
	logs, ok := handler.(InitLogHandler)
	if !ok {
		return Response{Error: "guest init logs are not supported by this daemon; upgrade kube-vm"}
	}
	after, err := InitLogsAfter(payload)
	if err != nil {
		return Response{Error: err.Error()}
	}
	snapshot, err := logs.InitLogs(uid, after)
	if err != nil {
		return Response{Error: err.Error()}
	}
	return Response{OK: true, UID: uid, InitLogs: &snapshot}
}
