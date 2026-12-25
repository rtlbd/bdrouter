package control

import (
	"context"
	"fmt"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
)

// Drain is the state of drain mode: new chat requests are refused, and those with a hold go on.
type Drain struct {
	On           bool       `json:"on"`
	Since        *time.Time `json:"since"`         // nil when off
	OpenRequests int64      `json:"open_requests"` // with a process that still works on them
	Quiet        bool       `json:"quiet"`         // nothing uses the gateway any more, and nothing will
}

// quietAfter is how long drain mode has to be on before nothing open means that nothing comes. The
// change of the setting has its time before it waits for the audit chain and commits, and a reservation
// that read the old value just before can commit a whole attempt later. The rest is a margin.
const quietAfter = audit.LockTimeout + billing.AttemptTimeout + 7*time.Second

// A request whose lease has ended has lost its process, and its call to the gateway with it.
const readDrain = `
SELECT s."on", CASE WHEN s."on" THEN s.updated_at END, o.requests,
       s."on" AND o.requests = 0 AND s.updated_at <= now() - $1::interval
  FROM (SELECT value::boolean AS "on", updated_at FROM system_settings WHERE key = 'inference_drain') s,
       (SELECT count(*) AS requests
          FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id
         WHERE r.status IN ('reserved', 'in_flight') AND h.lease_until > now()) o`

// ReadDrain reads the setting and what is open in one statement, by the clock of the database.
func ReadDrain(ctx context.Context, db settings.Querier) (Drain, error) {
	var d Drain
	if err := db.QueryRow(ctx, readDrain, quietAfter).Scan(&d.On, &d.Since, &d.OpenRequests, &d.Quiet); err != nil {
		return Drain{}, fmt.Errorf("read the drain mode: %w", err)
	}
	return d, nil
}
