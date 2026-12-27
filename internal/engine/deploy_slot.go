package engine

import (
	"context"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// DeploySlot defines the post-delivery extension point between WorkItem completion
// and DeliveryOut emission. In v1 this is a no-op stub (NoopV1DeploySlot).
type DeploySlot interface {
	Name() string
	OnDelivered(ctx context.Context, d domain.Delivery) (domain.DeploySlotState, error)
}

type NoopV1DeploySlot struct{}

func (NoopV1DeploySlot) Name() string {
	return "noop_v1"
}

func (NoopV1DeploySlot) OnDelivered(_ context.Context, _ domain.Delivery) (domain.DeploySlotState, error) {
	return domain.DeploySlotSkippedV1, nil
}
