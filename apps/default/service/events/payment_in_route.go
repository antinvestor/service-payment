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
	"fmt"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
)

// filterContactFromProfileByID finds a contact by ID in a profile
// Currently unused but may be needed for future functionality
/*
func filterContactFromProfileByID(profile *profilev1.ProfileObject, contactID string) *profilev1.ContactObject {
	for _, contact := range profile.GetContacts() {
		if contact.GetId() == contactID {
			return contact
		}
	}

	return nil
}
*/

type PaymentInRoute struct {
	eventMan    events.Manager
	paymentRepo repository.PaymentRepository
	routeRepo   repository.RouteRepository
}

// NewPaymentInRoute creates a new PaymentInRoute event handler with the required dependencies.
func NewPaymentInRoute(
	eventMan events.Manager,
	paymentRepo repository.PaymentRepository,
	routeRepo repository.RouteRepository,
) *PaymentInRoute {
	return &PaymentInRoute{
		eventMan:    eventMan,
		paymentRepo: paymentRepo,
		routeRepo:   routeRepo,
	}
}

func (event *PaymentInRoute) Name() string {
	return EventNamePaymentInRoute
}

func (event *PaymentInRoute) PayloadType() any {
	pType := ""
	return &pType
}

func (event *PaymentInRoute) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*string); !ok {
		return errors.New(" payload is not of type string")
	}

	return nil
}

func (event *PaymentInRoute) Execute(ctx context.Context, payload any) error {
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

	route, err := routePayment(ctx, event.routeRepo, models.RouteModeReceive, p)
	if err != nil {
		logger.WithError(err).Warn("could not route payment")

		if strings.Contains(err.Error(), "no routes matched for payment") {
			status := models.Status{
				EntityID:   p.GetID(),
				EntityType: "payment",
				State:      int32(commonv1.STATE_INACTIVE),
				Status:     int32(commonv1.STATUS_FAILED),
				Extra:      data.JSONMap{"error": err.Error()},
			}
			status.GenID(ctx)

			err = event.eventMan.Emit(ctx, EventNameStatusSave, &status)
			if err != nil {
				logger.WithError(err).Warn("could not emit status for save")
				return err
			}
			return nil
		}

		return err
	}

	p.RouteID = route.ID

	_, err = event.paymentRepo.Update(ctx, p, "route_id")
	if err != nil {
		logger.WithError(err).Warn("could not save routed payment to db")
		return err
	}

	evt := PaymentInQueue{}
	err = event.eventMan.Emit(ctx, evt.Name(), p.GetID())
	if err != nil {
		logger.WithError(err).Warn("could not queue out payment")
		return err
	}

	status := models.Status{
		EntityID:   p.GetID(),
		EntityType: "payment",
		State:      int32(commonv1.STATE_ACTIVE),
		Status:     int32(commonv1.STATUS_QUEUED),
		Extra:      make(map[string]interface{}),
	}
	status.GenID(ctx)
	err = event.eventMan.Emit(ctx, EventNameStatusSave, &status)
	if err != nil {
		logger.WithError(err).Warn("could not emit status for save")
		return err
	}

	return nil
}

func routePayment(
	ctx context.Context,
	routeRepo repository.RouteRepository,
	routeMode string,
	payment *models.Payment,
) (*models.Route, error) {
	var candidates []*models.Route
	if payment.RouteID != "" {
		route, err := routeRepo.GetByID(ctx, payment.RouteID)
		if err != nil && !data.ErrorIsNoRows(err) {
			return nil, err
		}
		if err == nil {
			candidates = append(candidates, route)
		}
	} else {
		var err error
		candidates, err = routeRepo.GetByModeTypeAndPartitionID(ctx,
			routeMode, payment.PaymentType, payment.PartitionID)
		if err != nil {
			return nil, err
		}
	}

	routes := make([]*models.Route, 0, len(candidates))
	for _, route := range candidates {
		_, err := paymentDestination(ctx, routeRepo, routeMode, route, payment)
		if errors.Is(err, repository.ErrRouteRefused) {
			util.Log(ctx).WithError(err).
				WithFields(map[string]any{"payment_id": payment.GetID(), "route_id": route.GetID()}).
				Error("payment route refused")
			continue
		}
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}

	if len(routes) == 0 {
		return nil, fmt.Errorf("no routes matched for payment : %s", payment.GetID())
	}
	return selectRoute(ctx, routes)
}

// paymentDestination is the destination route gives payment. A payment only
// takes a route of its own partition, in the route's direction.
func paymentDestination(
	ctx context.Context,
	routes repository.RouteLookup,
	routeMode string,
	route *models.Route,
	payment *models.Payment,
) (*models.Route, error) {
	if route.PartitionID != payment.PartitionID || !route.Carries(routeMode) {
		return nil, fmt.Errorf("%w: route %s does not carry payment %s",
			repository.ErrRouteRefused, route.GetID(), payment.GetID())
	}
	return repository.ResolveDestination(ctx, routes, route)
}

// routePublishers is the part of queue.Manager a route's publisher needs.
type routePublishers interface {
	GetPublisher(reference string) (queue.Publisher, error)
	AddPublisher(ctx context.Context, reference string, queueURL string) error
}

// ensureRoutePublisher returns the reference of the publisher for payment's
// route. The publisher is that of the route's destination, named by the
// destination's id and opened at the URI the deployment declared; it is
// registered the first time a payment uses it. The route is read and checked
// for every payment, so a changed, deleted or refused route takes effect at
// once, also where its publisher is already open.
//
// Asking the manager whether the publisher exists keeps this independent of
// the wording of Frame's "unknown publisher" error (Frame v3 says "publisher
// <ref> not found", v2 said "reference does not exist").
func ensureRoutePublisher(
	ctx context.Context,
	publishers routePublishers,
	routes repository.RouteLookup,
	routeMode string,
	payment *models.Payment,
) (string, error) {
	routeID := payment.RouteID
	if routeID == "" {
		return "", errors.New("no route id provided")
	}
	route, err := routes.GetByID(ctx, routeID)
	if err != nil {
		return "", fmt.Errorf("load route %s: %w", routeID, err)
	}
	destination, err := paymentDestination(ctx, routes, routeMode, route, payment)
	if err != nil {
		util.Log(ctx).WithError(err).
			WithFields(map[string]any{"payment_id": payment.GetID(), "route_id": routeID}).
			Error("could not resolve the payment route's destination")
		return "", err
	}
	reference := destination.GetID()
	if pub, getErr := publishers.GetPublisher(reference); getErr == nil && pub != nil {
		return reference, nil
	}
	if err = publishers.AddPublisher(ctx, reference, destination.URI); err != nil {
		return "", fmt.Errorf("add publisher for route %s: %w", routeID, data.DSN(destination.URI).ScrubError(err))
	}
	return reference, nil
}

func selectRoute(_ context.Context, routes []*models.Route) (*models.Route, error) {
	// TODO: find a simple way of routing payments mostly by settings
	// or contact and profile preferences
	if len(routes) == 0 {
		return nil, errors.New("no routes matched for payment")
	}

	return routes[0], nil
}
