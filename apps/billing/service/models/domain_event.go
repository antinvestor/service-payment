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

package models

import (
	"time"

	"github.com/pitabwire/frame/v3/data"
)

// DomainEvent is one billing fact written in the same transaction as the
// invoice or credit note it describes. A publisher delivers the payload
// and sets PublishedAt. Until that write lands, a later pass can publish
// the same row again. EventKey is the consumer idempotency id and is
// unique, so the fact is stored once.
type DomainEvent struct {
	data.BaseModel
	EventKey    string     `gorm:"column:event_key;type:varchar(200);not null;uniqueIndex" json:"event_key"`
	EventName   string     `gorm:"column:event_name;type:varchar(80);not null;index"       json:"event_name"`
	Payload     string     `gorm:"column:payload;type:text;not null"                       json:"payload"`
	PublishedAt *time.Time `gorm:"column:published_at;index"                               json:"published_at,omitempty"`
}

// TableName pins the table name.
func (DomainEvent) TableName() string { return "billing_domain_events" }
