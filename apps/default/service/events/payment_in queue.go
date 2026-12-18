// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package events

import (
	"context"
	"errors"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
)

type PaymentInQueue struct {
	qMan        queue.Manager
	eventMan    events.Manager
	paymentRepo repository.PaymentRepository
	routeRepo   repository.RouteRepository
	profileCli  profilev1connect.ProfileServiceClient
}

// NewPaymentInQueue creates a new PaymentInQueue event handler with the required dependencies.
func NewPaymentInQueue(
	qMan queue.Manager,
	eventMan events.Manager,
	paymentRepo repository.PaymentRepository,
	routeRepo repository.RouteRepository,
	profileCli profilev1connect.ProfileServiceClient,
) *PaymentInQueue {
	return &PaymentInQueue{
		qMan:        qMan,
		eventMan:    eventMan,
		paymentRepo: paymentRepo,
		routeRepo:   routeRepo,
		profileCli:  profileCli,
	}
}

func (event *PaymentInQueue) Name() string {
	return EventNamePaymentInQueue
}

func (event *PaymentInQueue) PayloadType() any {
	pType := ""
	return &pType
}

func (event *PaymentInQueue) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*string); !ok {
		return errors.New(" payload is not of type string")
	}

	return nil
}

func (event *PaymentInQueue) Execute(ctx context.Context, payload any) error {
	paymentIDPtr, ok := payload.(*string)
	if !ok {
		return errors.New("payload is not of type *string")
	}
	paymentID := *paymentIDPtr
	logger := util.Log(ctx).WithFields(map[string]any{"payment_id": paymentID, "type": event.Name()})
	logger.Debug("handling event")

	p, err := event.paymentRepo.GetByID(ctx, paymentID)
	if err != nil {
		return err
	}

	// Queue a payment for further processing by peripheral services; the
	// route's publisher is registered the first time a payment uses it.
	publisher, err := ensureRoutePublisher(ctx, event.qMan, event.routeRepo, models.RouteModeReceive, p)
	if err != nil {
		return err
	}
	err = event.qMan.Publish(ctx, publisher, p)
	if err != nil {
		return err
	}

	logger.WithField("route_id", p.RouteID).Debug("successfully routed in payment")

	// Unified status
	status := models.Status{
		EntityID:   p.GetID(),
		EntityType: "payment",
		State:      int32(commonv1.STATE_ACTIVE),
		Status:     int32(commonv1.STATUS_IN_PROCESS),
		Extra:      make(map[string]interface{}),
	}
	status.GenID(ctx)

	// Queue out payment status for further processing
	err = event.eventMan.Emit(ctx, EventNameStatusSave, &status)
	if err != nil {
		return err
	}

	return nil
}
