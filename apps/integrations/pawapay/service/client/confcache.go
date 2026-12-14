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

package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/pitabwire/frame/v3/cache"
)

// ActiveConfTTL is how long the account's active configuration is reused.
// pawaPay changes it only when an operator is activated, limited or closed.
const ActiveConfTTL = 10 * time.Minute

// ConfigurationCache reads the account's active configuration
// (https://docs.pawapay.io/v2/api-reference/toolkit/active-configuration)
// per operation type, cached per credentials for ActiveConfTTL.
type ConfigurationCache struct {
	cli   PawapayClient
	cache cache.Cache[string, *ActiveConfiguration]
}

// NewConfigurationCache caches cli's active configuration in memory.
func NewConfigurationCache(cli PawapayClient) *ConfigurationCache {
	return &ConfigurationCache{
		cli:   cli,
		cache: cache.NewGenericCache[string, *ActiveConfiguration](cache.NewInMemoryCache(), nil),
	}
}

// Get returns the configuration for operation (DEPOSIT, PAYOUT, …).
func (c *ConfigurationCache) Get(
	ctx context.Context, creds *Credentials, operation string,
) (*ActiveConfiguration, error) {
	sum := sha256.Sum256([]byte(creds.ResolveBaseURL() + "|" + creds.APIToken))
	key := hex.EncodeToString(sum[:8]) + "|" + operation
	if conf, found, err := c.cache.Get(ctx, key); err == nil && found && conf != nil {
		return conf, nil
	}
	conf, err := c.cli.ActiveConfiguration(ctx, creds, "", operation)
	if err != nil {
		return nil, fmt.Errorf("active configuration: %w", err)
	}
	_ = c.cache.Set(ctx, key, conf, ActiveConfTTL) // a miss only costs a lookup
	return conf, nil
}
