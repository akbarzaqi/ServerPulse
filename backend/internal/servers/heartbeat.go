package servers

import (
	"context"
	"log/slog"
	"time"
)

// CheckOfflineServers marks online servers whose last_seen is older than offlineAfter as offline
// and invokes onOffline for each transitioned server.
func CheckOfflineServers(ctx context.Context, store Store, offlineAfter time.Duration, onOffline func(Server)) error {
	if store == nil {
		return nil
	}
	if offlineAfter <= 0 {
		offlineAfter = DefaultOfflineAfter
	}

	cutoff := time.Now().UTC().Add(-offlineAfter)
	transitioned, err := store.MarkOfflineServers(ctx, cutoff)
	if err != nil {
		return err
	}
	if onOffline != nil {
		for _, srv := range transitioned {
			onOffline(srv)
		}
	}
	return nil
}

// StartHeartbeatMonitor periodically checks for stale online servers and marks them offline
// until ctx is canceled.
func StartHeartbeatMonitor(ctx context.Context, store Store, interval, offlineAfter time.Duration, onOffline func(Server)) {
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	if offlineAfter <= 0 {
		offlineAfter = DefaultOfflineAfter
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := CheckOfflineServers(ctx, store, offlineAfter, onOffline); err != nil {
					slog.ErrorContext(ctx, "heartbeat monitor sweep failed", "error", err)
				}
			}
		}
	}()
}
