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

package settingsclient

import (
	"context"
	"errors"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// ErrNoPartition means a settings lookup cannot name the partition it is for.
var ErrNoPartition = errors.New("settings lookup names no partition")

// Partition is the partition a setting belongs to.
type Partition struct {
	TenantID    string
	PartitionID string
}

// Valid reports a complete tenant and partition pair.
func (p Partition) Valid() bool { return p.TenantID != "" && p.PartitionID != "" }

// Context returns ctx naming the partition: the settings client sends it as
// X-Tenant-Id / X-Partition-Id, so the lookup is answered from that partition
// and not from the calling service's own. An incomplete partition is refused.
func (p Partition) Context(ctx context.Context) (context.Context, error) {
	if !p.Valid() {
		return nil, ErrNoPartition
	}
	return util.SetTenancy(ctx, &security.AuthenticationClaims{TenantID: p.TenantID, PartitionID: p.PartitionID}), nil
}

// RecordPartition is the partition owning a prompt or payment, as the payment
// service reports it with the record's status.
func RecordPartition(status *commonv1.StatusResponse) Partition {
	var extras data.JSONMap
	return StoredPartition(extras.FromProtoStruct(status.GetExtras()))
}

// StoredPartition is RecordPartition over a status's extras.
func StoredPartition(extras data.JSONMap) Partition {
	return Partition{
		TenantID:    extras.GetString(collection.ExtraRecordTenantID),
		PartitionID: extras.GetString(collection.ExtraRecordPartitionID),
	}
}

// ForRecord returns the context to resolve a record's credentials with. A
// named connection is read in the partition owning the record; without one
// the service's own account is used, no setting is read and ctx is returned
// as it is.
func ForRecord(ctx context.Context, connection string, owner Partition) (context.Context, error) {
	if connection == "" {
		return ctx, nil
	}
	return owner.Context(ctx)
}
