package ingress

import (
	"context"
	"log/slog"

	"github.com/qooqapp/qooq/internal/core"
)

// StopLeftover stops the proxy a previous run with -ingress left behind, for
// a daemon started without it.
//
// The proxy is an ordinary component with restart policy always, so nothing
// else ever stops it: the daemon keeps it running, and it keeps answering
// <name>.localhost with the routes it had when ingress was last on. Apps
// deployed since are wired to IP:port instead, so the reader is handed two
// sets of addresses that both open, and only one of them is the one the app
// was configured for (a browser on the .localhost one is refused by CORS).
//
// It is stopped, not removed: the next run with -ingress upserts the same
// component and starts it again.
func StopLeftover(ctx context.Context, svc *core.Service, log *slog.Logger) {
	comps, err := svc.List(ctx)
	if err != nil {
		log.Warn("ingress off: could not look for a leftover proxy", "err", err)
		return
	}
	for _, c := range comps {
		if c.Spec.Name != ComponentName || c.Spec.Namespace != "default" ||
			c.Status.DesiredState != core.DesiredRunning || c.Status.ContainerID == "" {
			continue
		}
		if _, err := svc.Stop(ctx, c.ID); err != nil {
			log.Warn("ingress off: could not stop the proxy left from a run with -ingress", "id", c.ID, "err", err)
			continue
		}
		log.Info("ingress off: stopped the proxy left from a run with -ingress; apps are reached on their host ports",
			"id", c.ID)
	}
}
