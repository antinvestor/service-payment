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

package business

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util/decimalx"
)

// LayawayService quotes plans and reads and edits the calling partition's
// layaway policy. Plans themselves are created by CreateInvoice.
type LayawayService struct {
	policies LayawayPolicySource
	now      func() time.Time
}

// NewLayawayService returns the layaway service over policies.
func NewLayawayService(policies LayawayPolicySource, now func() time.Time) *LayawayService {
	if policies == nil {
		policies = StaticLayawayPolicySource{Policy: DefaultLayawayPolicy()}
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &LayawayService{policies: policies, now: now}
}

// callerPartition is the partition of the authenticated caller.
func callerPartition(ctx context.Context) (string, error) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil || strings.TrimSpace(claims.GetPartitionID()) == "" {
		return "", fmt.Errorf("%w: the caller has no partition", ErrLayawayPolicyUnavailable)
	}
	return claims.GetPartitionID(), nil
}

// Policy resolves the caller's partition policy.
func (s *LayawayService) Policy(ctx context.Context) (LayawayPolicy, error) {
	partitionID, err := callerPartition(ctx)
	if err != nil {
		return LayawayPolicy{}, err
	}
	return s.policies.LayawayPolicy(ctx, partitionID)
}

// UpdatePolicy validates the patch against the edit bounds and writes only
// the fields it sets to the caller's partition.
func (s *LayawayService) UpdatePolicy(ctx context.Context, patch LayawayPolicyPatch) (LayawayPolicy, error) {
	props, err := patch.Properties()
	if err != nil {
		return LayawayPolicy{}, err
	}
	partitionID, err := callerPartition(ctx)
	if err != nil {
		return LayawayPolicy{}, err
	}
	if len(props) == 0 {
		return s.policies.LayawayPolicy(ctx, partitionID)
	}
	return s.policies.UpdateLayawayPolicy(ctx, partitionID, props)
}

// Quote builds the plan CreateInvoice would issue now for a sale of total
// in the caller's partition, with the same builder.
func (s *LayawayService) Quote(
	ctx context.Context, total decimalx.Decimal, currency string, terms LayawayTerms,
) (*LayawayPlan, LayawayPolicy, error) {
	policy, err := s.Policy(ctx)
	if err != nil {
		return nil, LayawayPolicy{}, err
	}
	if !policy.Enabled {
		return nil, policy, ErrLayawayDisabled
	}
	plan, err := BuildLayawaySchedule(total, currency, terms, policy, s.now())
	if err != nil {
		return nil, policy, err
	}
	return plan, policy, nil
}
