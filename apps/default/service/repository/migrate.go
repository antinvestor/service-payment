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

package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/util"
)

// Migrate runs the payment service's migrations through Frame's datastore
// manager on the migration pool: GORM AutoMigrate of the models, Frame's
// fail-closed tenancy install (row-level security on every model that
// embeds data.BaseModel, so a query only sees its bound tenancy), then the
// SQL files under migrationPath.
func Migrate(ctx context.Context, dsMan datastore.Manager, migrationPath string) error {
	logger := util.Log(ctx).WithField("function", "Migrate")

	if migrationPath == "" {
		return errors.New("migration path cannot be empty")
	}

	dbPool := dsMan.GetPool(ctx, datastore.DefaultMigrationPoolName)
	if dbPool == nil {
		dbPool = dsMan.GetPool(ctx, datastore.DefaultPoolName)
	}
	if dbPool == nil {
		return errors.New("could not get database pool")
	}

	logger.WithField("migration_path", migrationPath).Debug("starting database migration")
	if err := dsMan.Migrate(ctx, dbPool, migrationPath,
		&models.Payment{},
		&models.Cost{},
		&models.Status{},
		&models.Route{},
		&models.Account{},
		&models.Prompt{},
		&models.PaymentLink{},
	); err != nil {
		return fmt.Errorf("migrate payment datastore: %w", err)
	}
	logger.Debug("database migration completed successfully")
	return nil
}
