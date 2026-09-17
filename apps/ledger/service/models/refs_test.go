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

package models_test

import (
	"testing"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/pitabwire/frame/v2/data"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// createRequestWithTypedRefs builds a message shaped like the
// CreateTransactionRequest that carries idempotency_key / external_ref /
// source / book_id as typed fields (numbers 8-11), so the descriptor path
// of RefsFromRequest can be exercised ahead of the regenerated stubs.
func createRequestWithTypedRefs(t *testing.T, idempotencyKey, externalRef, source, bookID string) proto.Message {
	t.Helper()

	stringField := func(name string, number int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:   proto.String(name),
			Number: proto.Int32(number),
			Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
		}
	}

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("refs_test.proto"),
		Package: proto.String("ledger.v1.refstest"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("CreateTransactionRequest"),
			Field: []*descriptorpb.FieldDescriptorProto{
				stringField("id", 1),
				stringField(models.DataKeyIdempotencyKey, 8),
				stringField(models.DataKeyExternalRef, 9),
				stringField(models.DataKeySource, 10),
				stringField(models.DataKeyBookID, 11),
			},
		}},
	}, nil)
	require.NoError(t, err)

	message := dynamicpb.NewMessage(file.Messages().Get(0))
	set := func(name, value string) {
		field := message.Descriptor().Fields().ByName(protoreflect.Name(name))
		message.Set(field, protoreflect.ValueOfString(value))
	}
	set(models.DataKeyIdempotencyKey, idempotencyKey)
	set(models.DataKeyExternalRef, externalRef)
	set(models.DataKeySource, source)
	set(models.DataKeyBookID, bookID)

	return message
}

func TestRefsFromRequestReadsTypedFields(t *testing.T) {
	msg := createRequestWithTypedRefs(t, "event:contribution.settled:abc", "settle-1", "gfos", "group-book-1")

	refs := models.RefsFromRequest(msg, nil)

	require.Equal(t, "event:contribution.settled:abc", refs.IdempotencyKey)
	require.Equal(t, "settle-1", refs.ExternalRef)
	require.Equal(t, "gfos", refs.Source)
	require.Equal(t, "group-book-1", refs.BookID)
}

func TestRefsFromRequestTypedFieldsWinOverData(t *testing.T) {
	msg := createRequestWithTypedRefs(t, "typed-key", "typed-ref", "typed-source", "typed-book")
	dataMap := data.JSONMap{
		models.DataKeyIdempotencyKey: "data-key",
		models.DataKeyExternalRef:    "data-ref",
		models.DataKeySource:         "data-source",
		models.DataKeyBookID:         "data-book",
	}

	refs := models.RefsFromRequest(msg, dataMap)

	require.Equal(t, "typed-key", refs.IdempotencyKey)
	require.Equal(t, "typed-ref", refs.ExternalRef)
	require.Equal(t, "typed-source", refs.Source)
	require.Equal(t, "typed-book", refs.BookID)
}

// TestRefsFromRequestFallsBackToData covers the stubs in use today, whose
// CreateTransactionRequest has no such fields: the values ride in `data`
// under the same key names and must be picked up unchanged.
func TestRefsFromRequestFallsBackToData(t *testing.T) {
	dataMap := data.JSONMap{
		models.DataKeyIdempotencyKey: "webhook:mtn:abc123",
		models.DataKeyExternalRef:    "MP240101.1234",
		models.DataKeySource:         "mtn",
		models.DataKeyBookID:         "group-book-2",
	}

	refs := models.RefsFromRequest(&ledgerv1.CreateTransactionRequest{Id: "txn-1"}, dataMap)

	require.Equal(t, "webhook:mtn:abc123", refs.IdempotencyKey)
	require.Equal(t, "MP240101.1234", refs.ExternalRef)
	require.Equal(t, "mtn", refs.Source)
	require.Equal(t, "group-book-2", refs.BookID)
}

func TestRefsApplyLeavesUnsuppliedValuesAlone(t *testing.T) {
	existingBook := "book-existing"
	txn := &models.Transaction{
		IdempotencyKey: "existing-key",
		ExternalRef:    "existing-ref",
		Source:         "existing-source",
		BookID:         &existingBook,
	}

	models.TransactionRefs{Source: "gfos"}.Apply(txn)

	require.Equal(t, "existing-key", txn.IdempotencyKey)
	require.Equal(t, "existing-ref", txn.ExternalRef)
	require.Equal(t, "gfos", txn.Source)
	require.Equal(t, existingBook, *txn.BookID)
}
