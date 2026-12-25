package pricing

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
)

// PublicPrice is the list price of a model as everybody may see it, in USD. For a cost_plus price it is
// the result, never the mark-up.
type PublicPrice struct {
	Rates
	EffectiveFrom time.Time
}

// Public returns the list prices in force, by the id of the model. A model without a price is missing.
func (b Book) Public(context.Context) (map[uuid.UUID]PublicPrice, error) { return nil, unbuilt.Err }
