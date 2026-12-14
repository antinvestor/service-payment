// This is a generated file - do not edit.
//
// Generated from v1/billing.proto.

// @dart = 3.3

// ignore_for_file: annotate_overrides, camel_case_types, comment_references
// ignore_for_file: constant_identifier_names
// ignore_for_file: curly_braces_in_flow_control_structures
// ignore_for_file: deprecated_member_use_from_same_package, library_prefixes
// ignore_for_file: non_constant_identifier_names, prefer_relative_imports
// ignore_for_file: unused_import

import 'dart:convert' as $convert;
import 'dart:core' as $core;
import 'dart:typed_data' as $typed_data;

import 'package:protobuf/well_known_types/google/protobuf/struct.pbjson.dart'
    as $1;
import 'package:protobuf/well_known_types/google/protobuf/timestamp.pbjson.dart'
    as $0;

import '../common/v1/common.pbjson.dart' as $4;
import '../common/v1/money.pbjson.dart' as $2;
import '../google/type/interval.pbjson.dart' as $3;

@$core.Deprecated('Use pricingModelDescriptor instead')
const PricingModel$json = {
  '1': 'PricingModel',
  '2': [
    {'1': 'FLAT', '2': 0},
    {'1': 'PER_UNIT', '2': 1},
    {'1': 'TIERED', '2': 2},
    {'1': 'VOLUME', '2': 3},
    {'1': 'STAIRSTEP', '2': 4},
  ],
};

/// Descriptor for `PricingModel`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List pricingModelDescriptor = $convert.base64Decode(
    'CgxQcmljaW5nTW9kZWwSCAoERkxBVBAAEgwKCFBFUl9VTklUEAESCgoGVElFUkVEEAISCgoGVk'
    '9MVU1FEAMSDQoJU1RBSVJTVEVQEAQ=');

@$core.Deprecated('Use aggregationTypeDescriptor instead')
const AggregationType$json = {
  '1': 'AggregationType',
  '2': [
    {'1': 'SUM', '2': 0},
    {'1': 'COUNT', '2': 1},
    {'1': 'MAX', '2': 2},
    {'1': 'MIN', '2': 3},
    {'1': 'AVG', '2': 4},
    {'1': 'LAST', '2': 5},
  ],
};

/// Descriptor for `AggregationType`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List aggregationTypeDescriptor = $convert.base64Decode(
    'Cg9BZ2dyZWdhdGlvblR5cGUSBwoDU1VNEAASCQoFQ09VTlQQARIHCgNNQVgQAhIHCgNNSU4QAx'
    'IHCgNBVkcQBBIICgRMQVNUEAU=');

@$core.Deprecated('Use subscriptionStateDescriptor instead')
const SubscriptionState$json = {
  '1': 'SubscriptionState',
  '2': [
    {'1': 'SUBSCRIPTION_ACTIVE', '2': 0},
    {'1': 'SUBSCRIPTION_CANCELLED', '2': 1},
    {'1': 'SUBSCRIPTION_EXPIRED', '2': 2},
    {'1': 'SUBSCRIPTION_PENDING', '2': 3},
    {'1': 'SUBSCRIPTION_SUSPENDED', '2': 4},
  ],
};

/// Descriptor for `SubscriptionState`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List subscriptionStateDescriptor = $convert.base64Decode(
    'ChFTdWJzY3JpcHRpb25TdGF0ZRIXChNTVUJTQ1JJUFRJT05fQUNUSVZFEAASGgoWU1VCU0NSSV'
    'BUSU9OX0NBTkNFTExFRBABEhgKFFNVQlNDUklQVElPTl9FWFBJUkVEEAISGAoUU1VCU0NSSVBU'
    'SU9OX1BFTkRJTkcQAxIaChZTVUJTQ1JJUFRJT05fU1VTUEVOREVEEAQ=');

@$core.Deprecated('Use invoiceStateDescriptor instead')
const InvoiceState$json = {
  '1': 'InvoiceState',
  '2': [
    {'1': 'INVOICE_DRAFT', '2': 0},
    {'1': 'INVOICE_ISSUED', '2': 1},
    {'1': 'INVOICE_PAID', '2': 2},
    {'1': 'INVOICE_VOIDED', '2': 3},
    {'1': 'INVOICE_OVERDUE', '2': 4},
    {'1': 'INVOICE_PARTIALLY_PAID', '2': 5},
    {'1': 'INVOICE_CREDITED', '2': 6},
  ],
};

/// Descriptor for `InvoiceState`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List invoiceStateDescriptor = $convert.base64Decode(
    'CgxJbnZvaWNlU3RhdGUSEQoNSU5WT0lDRV9EUkFGVBAAEhIKDklOVk9JQ0VfSVNTVUVEEAESEA'
    'oMSU5WT0lDRV9QQUlEEAISEgoOSU5WT0lDRV9WT0lERUQQAxITCg9JTlZPSUNFX09WRVJEVUUQ'
    'BBIaChZJTlZPSUNFX1BBUlRJQUxMWV9QQUlEEAUSFAoQSU5WT0lDRV9DUkVESVRFRBAG');

@$core.Deprecated('Use receiptKindDescriptor instead')
const ReceiptKind$json = {
  '1': 'ReceiptKind',
  '2': [
    {'1': 'RECEIPT_KIND_UNSPECIFIED', '2': 0},
    {'1': 'RECEIPT_KIND_PAYMENT', '2': 1},
    {'1': 'RECEIPT_KIND_RECORDED', '2': 2},
  ],
};

/// Descriptor for `ReceiptKind`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List receiptKindDescriptor = $convert.base64Decode(
    'CgtSZWNlaXB0S2luZBIcChhSRUNFSVBUX0tJTkRfVU5TUEVDSUZJRUQQABIYChRSRUNFSVBUX0'
    'tJTkRfUEFZTUVOVBABEhkKFVJFQ0VJUFRfS0lORF9SRUNPUkRFRBAC');

@$core.Deprecated('Use creditNoteReasonDescriptor instead')
const CreditNoteReason$json = {
  '1': 'CreditNoteReason',
  '2': [
    {'1': 'CREDIT_NOTE_REASON_UNSPECIFIED', '2': 0},
    {'1': 'CREDIT_NOTE_REASON_REFUND', '2': 1},
    {'1': 'CREDIT_NOTE_REASON_CHARGEBACK', '2': 2},
    {'1': 'CREDIT_NOTE_REASON_ADJUSTMENT', '2': 3},
    {'1': 'CREDIT_NOTE_REASON_CANCELLATION', '2': 4},
  ],
};

/// Descriptor for `CreditNoteReason`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List creditNoteReasonDescriptor = $convert.base64Decode(
    'ChBDcmVkaXROb3RlUmVhc29uEiIKHkNSRURJVF9OT1RFX1JFQVNPTl9VTlNQRUNJRklFRBAAEh'
    '0KGUNSRURJVF9OT1RFX1JFQVNPTl9SRUZVTkQQARIhCh1DUkVESVRfTk9URV9SRUFTT05fQ0hB'
    'UkdFQkFDSxACEiEKHUNSRURJVF9OT1RFX1JFQVNPTl9BREpVU1RNRU5UEAMSIwofQ1JFRElUX0'
    '5PVEVfUkVBU09OX0NBTkNFTExBVElPThAE');

@$core.Deprecated('Use billingRunStateDescriptor instead')
const BillingRunState$json = {
  '1': 'BillingRunState',
  '2': [
    {'1': 'BILLING_RUN_PENDING', '2': 0},
    {'1': 'BILLING_RUN_METERING', '2': 1},
    {'1': 'BILLING_RUN_RATING', '2': 2},
    {'1': 'BILLING_RUN_DISCOUNTING', '2': 3},
    {'1': 'BILLING_RUN_CREDITING', '2': 4},
    {'1': 'BILLING_RUN_INVOICING', '2': 5},
    {'1': 'BILLING_RUN_POSTING', '2': 6},
    {'1': 'BILLING_RUN_COMPLETED', '2': 7},
    {'1': 'BILLING_RUN_FAILED', '2': 8},
  ],
};

/// Descriptor for `BillingRunState`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List billingRunStateDescriptor = $convert.base64Decode(
    'Cg9CaWxsaW5nUnVuU3RhdGUSFwoTQklMTElOR19SVU5fUEVORElORxAAEhgKFEJJTExJTkdfUl'
    'VOX01FVEVSSU5HEAESFgoSQklMTElOR19SVU5fUkFUSU5HEAISGwoXQklMTElOR19SVU5fRElT'
    'Q09VTlRJTkcQAxIZChVCSUxMSU5HX1JVTl9DUkVESVRJTkcQBBIZChVCSUxMSU5HX1JVTl9JTl'
    'ZPSUNJTkcQBRIXChNCSUxMSU5HX1JVTl9QT1NUSU5HEAYSGQoVQklMTElOR19SVU5fQ09NUExF'
    'VEVEEAcSFgoSQklMTElOR19SVU5fRkFJTEVEEAg=');

@$core.Deprecated('Use discountTypeDescriptor instead')
const DiscountType$json = {
  '1': 'DiscountType',
  '2': [
    {'1': 'DISCOUNT_PERCENTAGE', '2': 0},
    {'1': 'DISCOUNT_FIXED', '2': 1},
  ],
};

/// Descriptor for `DiscountType`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List discountTypeDescriptor = $convert.base64Decode(
    'CgxEaXNjb3VudFR5cGUSFwoTRElTQ09VTlRfUEVSQ0VOVEFHRRAAEhIKDkRJU0NPVU5UX0ZJWE'
    'VEEAE=');

@$core.Deprecated('Use creditEntryTypeDescriptor instead')
const CreditEntryType$json = {
  '1': 'CreditEntryType',
  '2': [
    {'1': 'CREDIT_GRANT', '2': 0},
    {'1': 'CREDIT_CONSUME', '2': 1},
    {'1': 'CREDIT_EXPIRE', '2': 2},
    {'1': 'CREDIT_REFUND', '2': 3},
  ],
};

/// Descriptor for `CreditEntryType`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List creditEntryTypeDescriptor = $convert.base64Decode(
    'Cg9DcmVkaXRFbnRyeVR5cGUSEAoMQ1JFRElUX0dSQU5UEAASEgoOQ1JFRElUX0NPTlNVTUUQAR'
    'IRCg1DUkVESVRfRVhQSVJFEAISEQoNQ1JFRElUX1JFRlVORBAD');

@$core.Deprecated('Use invoiceLineTypeDescriptor instead')
const InvoiceLineType$json = {
  '1': 'InvoiceLineType',
  '2': [
    {'1': 'LINE_USAGE', '2': 0},
    {'1': 'LINE_FLAT', '2': 1},
    {'1': 'LINE_DISCOUNT', '2': 2},
    {'1': 'LINE_CREDIT', '2': 3},
  ],
};

/// Descriptor for `InvoiceLineType`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List invoiceLineTypeDescriptor = $convert.base64Decode(
    'Cg9JbnZvaWNlTGluZVR5cGUSDgoKTElORV9VU0FHRRAAEg0KCUxJTkVfRkxBVBABEhEKDUxJTk'
    'VfRElTQ09VTlQQAhIPCgtMSU5FX0NSRURJVBAD');

@$core.Deprecated('Use layawayFrequencyDescriptor instead')
const LayawayFrequency$json = {
  '1': 'LayawayFrequency',
  '2': [
    {'1': 'LAYAWAY_FREQUENCY_UNSPECIFIED', '2': 0},
    {'1': 'LAYAWAY_FREQUENCY_WEEKLY', '2': 1},
    {'1': 'LAYAWAY_FREQUENCY_FORTNIGHTLY', '2': 2},
    {'1': 'LAYAWAY_FREQUENCY_MONTHLY', '2': 3},
  ],
};

/// Descriptor for `LayawayFrequency`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List layawayFrequencyDescriptor = $convert.base64Decode(
    'ChBMYXlhd2F5RnJlcXVlbmN5EiEKHUxBWUFXQVlfRlJFUVVFTkNZX1VOU1BFQ0lGSUVEEAASHA'
    'oYTEFZQVdBWV9GUkVRVUVOQ1lfV0VFS0xZEAESIQodTEFZQVdBWV9GUkVRVUVOQ1lfRk9SVE5J'
    'R0hUTFkQAhIdChlMQVlBV0FZX0ZSRVFVRU5DWV9NT05USExZEAM=');

@$core.Deprecated('Use layawayStatusDescriptor instead')
const LayawayStatus$json = {
  '1': 'LayawayStatus',
  '2': [
    {'1': 'LAYAWAY_STATUS_UNSPECIFIED', '2': 0},
    {'1': 'LAYAWAY_STATUS_AWAITING_DEPOSIT', '2': 1},
    {'1': 'LAYAWAY_STATUS_ACTIVE', '2': 2},
    {'1': 'LAYAWAY_STATUS_OVERDUE', '2': 3},
    {'1': 'LAYAWAY_STATUS_COMPLETED', '2': 4},
    {'1': 'LAYAWAY_STATUS_LAPSED', '2': 5},
    {'1': 'LAYAWAY_STATUS_CANCELLED', '2': 6},
    {'1': 'LAYAWAY_STATUS_FORFEITED', '2': 7},
  ],
};

/// Descriptor for `LayawayStatus`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List layawayStatusDescriptor = $convert.base64Decode(
    'Cg1MYXlhd2F5U3RhdHVzEh4KGkxBWUFXQVlfU1RBVFVTX1VOU1BFQ0lGSUVEEAASIwofTEFZQV'
    'dBWV9TVEFUVVNfQVdBSVRJTkdfREVQT1NJVBABEhkKFUxBWUFXQVlfU1RBVFVTX0FDVElWRRAC'
    'EhoKFkxBWUFXQVlfU1RBVFVTX09WRVJEVUUQAxIcChhMQVlBV0FZX1NUQVRVU19DT01QTEVURU'
    'QQBBIZChVMQVlBV0FZX1NUQVRVU19MQVBTRUQQBRIcChhMQVlBV0FZX1NUQVRVU19DQU5DRUxM'
    'RUQQBhIcChhMQVlBV0FZX1NUQVRVU19GT1JGRUlURUQQBw==');

@$core.Deprecated('Use layawayEntryStatusDescriptor instead')
const LayawayEntryStatus$json = {
  '1': 'LayawayEntryStatus',
  '2': [
    {'1': 'LAYAWAY_ENTRY_STATUS_UNSPECIFIED', '2': 0},
    {'1': 'LAYAWAY_ENTRY_STATUS_UPCOMING', '2': 1},
    {'1': 'LAYAWAY_ENTRY_STATUS_DUE', '2': 2},
    {'1': 'LAYAWAY_ENTRY_STATUS_PART_PAID', '2': 3},
    {'1': 'LAYAWAY_ENTRY_STATUS_PAID', '2': 4},
    {'1': 'LAYAWAY_ENTRY_STATUS_MISSED', '2': 5},
  ],
};

/// Descriptor for `LayawayEntryStatus`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List layawayEntryStatusDescriptor = $convert.base64Decode(
    'ChJMYXlhd2F5RW50cnlTdGF0dXMSJAogTEFZQVdBWV9FTlRSWV9TVEFUVVNfVU5TUEVDSUZJRU'
    'QQABIhCh1MQVlBV0FZX0VOVFJZX1NUQVRVU19VUENPTUlORxABEhwKGExBWUFXQVlfRU5UUllf'
    'U1RBVFVTX0RVRRACEiIKHkxBWUFXQVlfRU5UUllfU1RBVFVTX1BBUlRfUEFJRBADEh0KGUxBWU'
    'FXQVlfRU5UUllfU1RBVFVTX1BBSUQQBBIfChtMQVlBV0FZX0VOVFJZX1NUQVRVU19NSVNTRUQQ'
    'BQ==');

@$core.Deprecated('Use layawayCancelInitiatorDescriptor instead')
const LayawayCancelInitiator$json = {
  '1': 'LayawayCancelInitiator',
  '2': [
    {'1': 'LAYAWAY_CANCEL_INITIATOR_UNSPECIFIED', '2': 0},
    {'1': 'LAYAWAY_CANCEL_INITIATOR_CUSTOMER', '2': 1},
    {'1': 'LAYAWAY_CANCEL_INITIATOR_MERCHANT', '2': 2},
    {'1': 'LAYAWAY_CANCEL_INITIATOR_SYSTEM', '2': 3},
  ],
};

/// Descriptor for `LayawayCancelInitiator`. Decode as a `google.protobuf.EnumDescriptorProto`.
final $typed_data.Uint8List layawayCancelInitiatorDescriptor = $convert.base64Decode(
    'ChZMYXlhd2F5Q2FuY2VsSW5pdGlhdG9yEigKJExBWUFXQVlfQ0FOQ0VMX0lOSVRJQVRPUl9VTl'
    'NQRUNJRklFRBAAEiUKIUxBWUFXQVlfQ0FOQ0VMX0lOSVRJQVRPUl9DVVNUT01FUhABEiUKIUxB'
    'WUFXQVlfQ0FOQ0VMX0lOSVRJQVRPUl9NRVJDSEFOVBACEiMKH0xBWUFXQVlfQ0FOQ0VMX0lOSV'
    'RJQVRPUl9TWVNURU0QAw==');

@$core.Deprecated('Use catalogVersionDescriptor instead')
const CatalogVersion$json = {
  '1': 'CatalogVersion',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'catalog_id', '3': 2, '4': 1, '5': 9, '10': 'catalogId'},
    {'1': 'version', '3': 3, '4': 1, '5': 5, '10': 'version'},
    {'1': 'name', '3': 4, '4': 1, '5': 9, '10': 'name'},
    {'1': 'currency', '3': 5, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'published_at',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'publishedAt'
    },
    {
      '1': 'effective_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'effectiveAt'
    },
    {
      '1': 'retired_at',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'retiredAt'
    },
    {
      '1': 'data',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {
      '1': 'plans',
      '3': 10,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Plan',
      '10': 'plans'
    },
  ],
};

/// Descriptor for `CatalogVersion`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List catalogVersionDescriptor = $convert.base64Decode(
    'Cg5DYXRhbG9nVmVyc2lvbhIOCgJpZBgBIAEoCVICaWQSHQoKY2F0YWxvZ19pZBgCIAEoCVIJY2'
    'F0YWxvZ0lkEhgKB3ZlcnNpb24YAyABKAVSB3ZlcnNpb24SEgoEbmFtZRgEIAEoCVIEbmFtZRIa'
    'CghjdXJyZW5jeRgFIAEoCVIIY3VycmVuY3kSPQoMcHVibGlzaGVkX2F0GAYgASgLMhouZ29vZ2'
    'xlLnByb3RvYnVmLlRpbWVzdGFtcFILcHVibGlzaGVkQXQSPQoMZWZmZWN0aXZlX2F0GAcgASgL'
    'MhouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFILZWZmZWN0aXZlQXQSOQoKcmV0aXJlZF9hdB'
    'gIIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSCXJldGlyZWRBdBIrCgRkYXRhGAkg'
    'ASgLMhcuZ29vZ2xlLnByb3RvYnVmLlN0cnVjdFIEZGF0YRImCgVwbGFucxgKIAMoCzIQLmJpbG'
    'xpbmcudjEuUGxhblIFcGxhbnM=');

@$core.Deprecated('Use planDescriptor instead')
const Plan$json = {
  '1': 'Plan',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {
      '1': 'catalog_version_id',
      '3': 2,
      '4': 1,
      '5': 9,
      '10': 'catalogVersionId'
    },
    {'1': 'external_id', '3': 3, '4': 1, '5': 9, '10': 'externalId'},
    {'1': 'name', '3': 4, '4': 1, '5': 9, '10': 'name'},
    {'1': 'description', '3': 5, '4': 1, '5': 9, '10': 'description'},
    {
      '1': 'data',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {
      '1': 'components',
      '3': 7,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Component',
      '10': 'components'
    },
  ],
};

/// Descriptor for `Plan`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List planDescriptor = $convert.base64Decode(
    'CgRQbGFuEg4KAmlkGAEgASgJUgJpZBIsChJjYXRhbG9nX3ZlcnNpb25faWQYAiABKAlSEGNhdG'
    'Fsb2dWZXJzaW9uSWQSHwoLZXh0ZXJuYWxfaWQYAyABKAlSCmV4dGVybmFsSWQSEgoEbmFtZRgE'
    'IAEoCVIEbmFtZRIgCgtkZXNjcmlwdGlvbhgFIAEoCVILZGVzY3JpcHRpb24SKwoEZGF0YRgGIA'
    'EoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RSBGRhdGESNQoKY29tcG9uZW50cxgHIAMoCzIV'
    'LmJpbGxpbmcudjEuQ29tcG9uZW50Ugpjb21wb25lbnRz');

@$core.Deprecated('Use componentDescriptor instead')
const Component$json = {
  '1': 'Component',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'plan_id', '3': 2, '4': 1, '5': 9, '10': 'planId'},
    {'1': 'external_id', '3': 3, '4': 1, '5': 9, '10': 'externalId'},
    {'1': 'name', '3': 4, '4': 1, '5': 9, '10': 'name'},
    {'1': 'metric_key', '3': 5, '4': 1, '5': 9, '10': 'metricKey'},
    {
      '1': 'pricing_model',
      '3': 6,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.PricingModel',
      '10': 'pricingModel'
    },
    {
      '1': 'aggregation_type',
      '3': 7,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.AggregationType',
      '10': 'aggregationType'
    },
    {'1': 'unit_name', '3': 8, '4': 1, '5': 9, '10': 'unitName'},
    {
      '1': 'free_quantity',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'freeQuantity'
    },
    {
      '1': 'minimum_charge',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'minimumCharge'
    },
    {
      '1': 'data',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {
      '1': 'tiers',
      '3': 12,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Tier',
      '10': 'tiers'
    },
  ],
};

/// Descriptor for `Component`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List componentDescriptor = $convert.base64Decode(
    'CglDb21wb25lbnQSDgoCaWQYASABKAlSAmlkEhcKB3BsYW5faWQYAiABKAlSBnBsYW5JZBIfCg'
    'tleHRlcm5hbF9pZBgDIAEoCVIKZXh0ZXJuYWxJZBISCgRuYW1lGAQgASgJUgRuYW1lEh0KCm1l'
    'dHJpY19rZXkYBSABKAlSCW1ldHJpY0tleRI9Cg1wcmljaW5nX21vZGVsGAYgASgOMhguYmlsbG'
    'luZy52MS5QcmljaW5nTW9kZWxSDHByaWNpbmdNb2RlbBJGChBhZ2dyZWdhdGlvbl90eXBlGAcg'
    'ASgOMhsuYmlsbGluZy52MS5BZ2dyZWdhdGlvblR5cGVSD2FnZ3JlZ2F0aW9uVHlwZRIbCgl1bm'
    'l0X25hbWUYCCABKAlSCHVuaXROYW1lEjUKDWZyZWVfcXVhbnRpdHkYCSABKAsyEC5jb21tb24u'
    'djEuTW9uZXlSDGZyZWVRdWFudGl0eRI3Cg5taW5pbXVtX2NoYXJnZRgKIAEoCzIQLmNvbW1vbi'
    '52MS5Nb25leVINbWluaW11bUNoYXJnZRIrCgRkYXRhGAsgASgLMhcuZ29vZ2xlLnByb3RvYnVm'
    'LlN0cnVjdFIEZGF0YRImCgV0aWVycxgMIAMoCzIQLmJpbGxpbmcudjEuVGllclIFdGllcnM=');

@$core.Deprecated('Use tierDescriptor instead')
const Tier$json = {
  '1': 'Tier',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'component_id', '3': 2, '4': 1, '5': 9, '10': 'componentId'},
    {'1': 'sort_order', '3': 3, '4': 1, '5': 5, '10': 'sortOrder'},
    {
      '1': 'lower_bound',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'lowerBound'
    },
    {
      '1': 'upper_bound',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'upperBound'
    },
    {
      '1': 'unit_price',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'unitPrice'
    },
    {
      '1': 'flat_fee',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'flatFee'
    },
  ],
};

/// Descriptor for `Tier`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List tierDescriptor = $convert.base64Decode(
    'CgRUaWVyEg4KAmlkGAEgASgJUgJpZBIhCgxjb21wb25lbnRfaWQYAiABKAlSC2NvbXBvbmVudE'
    'lkEh0KCnNvcnRfb3JkZXIYAyABKAVSCXNvcnRPcmRlchIxCgtsb3dlcl9ib3VuZBgEIAEoCzIQ'
    'LmNvbW1vbi52MS5Nb25leVIKbG93ZXJCb3VuZBIxCgt1cHBlcl9ib3VuZBgFIAEoCzIQLmNvbW'
    '1vbi52MS5Nb25leVIKdXBwZXJCb3VuZBIvCgp1bml0X3ByaWNlGAYgASgLMhAuY29tbW9uLnYx'
    'Lk1vbmV5Ugl1bml0UHJpY2USKwoIZmxhdF9mZWUYByABKAsyEC5jb21tb24udjEuTW9uZXlSB2'
    'ZsYXRGZWU=');

@$core.Deprecated('Use subscriptionDescriptor instead')
const Subscription$json = {
  '1': 'Subscription',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'profile_id', '3': 2, '4': 1, '5': 9, '10': 'profileId'},
    {
      '1': 'catalog_version_id',
      '3': 3,
      '4': 1,
      '5': 9,
      '10': 'catalogVersionId'
    },
    {'1': 'plan_id', '3': 4, '4': 1, '5': 9, '10': 'planId'},
    {
      '1': 'state',
      '3': 5,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.SubscriptionState',
      '10': 'state'
    },
    {
      '1': 'start_at',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startAt'
    },
    {
      '1': 'end_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'endAt'
    },
    {
      '1': 'cancelled_at',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'cancelledAt'
    },
    {
      '1': 'billing_anchor',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'billingAnchor'
    },
    {'1': 'currency', '3': 10, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'data',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `Subscription`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List subscriptionDescriptor = $convert.base64Decode(
    'CgxTdWJzY3JpcHRpb24SDgoCaWQYASABKAlSAmlkEh0KCnByb2ZpbGVfaWQYAiABKAlSCXByb2'
    'ZpbGVJZBIsChJjYXRhbG9nX3ZlcnNpb25faWQYAyABKAlSEGNhdGFsb2dWZXJzaW9uSWQSFwoH'
    'cGxhbl9pZBgEIAEoCVIGcGxhbklkEjMKBXN0YXRlGAUgASgOMh0uYmlsbGluZy52MS5TdWJzY3'
    'JpcHRpb25TdGF0ZVIFc3RhdGUSNQoIc3RhcnRfYXQYBiABKAsyGi5nb29nbGUucHJvdG9idWYu'
    'VGltZXN0YW1wUgdzdGFydEF0EjEKBmVuZF9hdBgHIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW'
    '1lc3RhbXBSBWVuZEF0Ej0KDGNhbmNlbGxlZF9hdBgIIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5U'
    'aW1lc3RhbXBSC2NhbmNlbGxlZEF0EkEKDmJpbGxpbmdfYW5jaG9yGAkgASgLMhouZ29vZ2xlLn'
    'Byb3RvYnVmLlRpbWVzdGFtcFINYmlsbGluZ0FuY2hvchIaCghjdXJyZW5jeRgKIAEoCVIIY3Vy'
    'cmVuY3kSKwoEZGF0YRgLIAEoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RSBGRhdGE=');

@$core.Deprecated('Use usageEventDescriptor instead')
const UsageEvent$json = {
  '1': 'UsageEvent',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'subscription_id', '3': 3, '4': 1, '5': 9, '10': 'subscriptionId'},
    {'1': 'metric_key', '3': 5, '4': 1, '5': 9, '10': 'metricKey'},
    {'1': 'description', '3': 2, '4': 1, '5': 9, '10': 'description'},
    {'1': 'quantity', '3': 6, '4': 1, '5': 1, '10': 'quantity'},
    {'1': 'unit', '3': 12, '4': 1, '5': 9, '10': 'unit'},
    {
      '1': 'timestamp',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'timestamp'
    },
    {
      '1': 'interval',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.google.type.Interval',
      '10': 'interval'
    },
    {
      '1': 'amount',
      '3': 13,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'properties',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'properties'
    },
    {'1': 'group_id', '3': 14, '4': 1, '5': 9, '10': 'groupId'},
  ],
};

/// Descriptor for `UsageEvent`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List usageEventDescriptor = $convert.base64Decode(
    'CgpVc2FnZUV2ZW50Eg4KAmlkGAEgASgJUgJpZBInCg9zdWJzY3JpcHRpb25faWQYAyABKAlSDn'
    'N1YnNjcmlwdGlvbklkEh0KCm1ldHJpY19rZXkYBSABKAlSCW1ldHJpY0tleRIgCgtkZXNjcmlw'
    'dGlvbhgCIAEoCVILZGVzY3JpcHRpb24SGgoIcXVhbnRpdHkYBiABKAFSCHF1YW50aXR5EhIKBH'
    'VuaXQYDCABKAlSBHVuaXQSOAoJdGltZXN0YW1wGAcgASgLMhouZ29vZ2xlLnByb3RvYnVmLlRp'
    'bWVzdGFtcFIJdGltZXN0YW1wEjEKCGludGVydmFsGAsgASgLMhUuZ29vZ2xlLnR5cGUuSW50ZX'
    'J2YWxSCGludGVydmFsEigKBmFtb3VudBgNIAEoCzIQLmNvbW1vbi52MS5Nb25leVIGYW1vdW50'
    'EjcKCnByb3BlcnRpZXMYCCABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydWN0Ugpwcm9wZXJ0aW'
    'VzEhkKCGdyb3VwX2lkGA4gASgJUgdncm91cElk');

@$core.Deprecated('Use invoiceDescriptor instead')
const Invoice$json = {
  '1': 'Invoice',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'billing_run_id', '3': 2, '4': 1, '5': 9, '10': 'billingRunId'},
    {'1': 'profile_id', '3': 3, '4': 1, '5': 9, '10': 'profileId'},
    {'1': 'subscription_id', '3': 4, '4': 1, '5': 9, '10': 'subscriptionId'},
    {'1': 'invoice_number', '3': 5, '4': 1, '5': 9, '10': 'invoiceNumber'},
    {
      '1': 'state',
      '3': 6,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.InvoiceState',
      '10': 'state'
    },
    {'1': 'currency', '3': 7, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'subtotal_amount',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'subtotalAmount'
    },
    {
      '1': 'discount_amount',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'discountAmount'
    },
    {
      '1': 'credit_amount',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'creditAmount'
    },
    {
      '1': 'total_amount',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'totalAmount'
    },
    {
      '1': 'period_start',
      '3': 12,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodStart'
    },
    {
      '1': 'period_end',
      '3': 13,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodEnd'
    },
    {
      '1': 'issued_at',
      '3': 14,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'issuedAt'
    },
    {
      '1': 'due_at',
      '3': 15,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'dueAt'
    },
    {
      '1': 'paid_at',
      '3': 16,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'paidAt'
    },
    {'1': 'ledger_txn_id', '3': 17, '4': 1, '5': 9, '10': 'ledgerTxnId'},
    {
      '1': 'data',
      '3': 18,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {
      '1': 'lines',
      '3': 19,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.InvoiceLine',
      '10': 'lines'
    },
    {'1': 'contact_id', '3': 20, '4': 1, '5': 9, '10': 'contactId'},
    {'1': 'source_type', '3': 21, '4': 1, '5': 9, '10': 'sourceType'},
    {'1': 'source_ref', '3': 22, '4': 1, '5': 9, '10': 'sourceRef'},
    {
      '1': 'tax_amount',
      '3': 23,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'taxAmount'
    },
    {
      '1': 'amount_paid',
      '3': 24,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amountPaid'
    },
    {
      '1': 'amount_credited',
      '3': 25,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amountCredited'
    },
    {
      '1': 'payment_terms_days',
      '3': 26,
      '4': 1,
      '5': 5,
      '10': 'paymentTermsDays'
    },
    {'1': 'hosted_url', '3': 27, '4': 1, '5': 9, '10': 'hostedUrl'},
    {
      '1': 'receipts',
      '3': 28,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Receipt',
      '10': 'receipts'
    },
    {
      '1': 'credit_notes',
      '3': 29,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.CreditNote',
      '10': 'creditNotes'
    },
    {'1': 'fiscal_status', '3': 30, '4': 1, '5': 9, '10': 'fiscalStatus'},
    {'1': 'fiscal_ref', '3': 31, '4': 1, '5': 9, '10': 'fiscalRef'},
    {'1': 'overpaid', '3': 32, '4': 1, '5': 8, '10': 'overpaid'},
    {
      '1': 'layaway',
      '3': 33,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPlan',
      '10': 'layaway'
    },
  ],
};

/// Descriptor for `Invoice`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List invoiceDescriptor = $convert.base64Decode(
    'CgdJbnZvaWNlEg4KAmlkGAEgASgJUgJpZBIkCg5iaWxsaW5nX3J1bl9pZBgCIAEoCVIMYmlsbG'
    'luZ1J1bklkEh0KCnByb2ZpbGVfaWQYAyABKAlSCXByb2ZpbGVJZBInCg9zdWJzY3JpcHRpb25f'
    'aWQYBCABKAlSDnN1YnNjcmlwdGlvbklkEiUKDmludm9pY2VfbnVtYmVyGAUgASgJUg1pbnZvaW'
    'NlTnVtYmVyEi4KBXN0YXRlGAYgASgOMhguYmlsbGluZy52MS5JbnZvaWNlU3RhdGVSBXN0YXRl'
    'EhoKCGN1cnJlbmN5GAcgASgJUghjdXJyZW5jeRI5Cg9zdWJ0b3RhbF9hbW91bnQYCCABKAsyEC'
    '5jb21tb24udjEuTW9uZXlSDnN1YnRvdGFsQW1vdW50EjkKD2Rpc2NvdW50X2Ftb3VudBgJIAEo'
    'CzIQLmNvbW1vbi52MS5Nb25leVIOZGlzY291bnRBbW91bnQSNQoNY3JlZGl0X2Ftb3VudBgKIA'
    'EoCzIQLmNvbW1vbi52MS5Nb25leVIMY3JlZGl0QW1vdW50EjMKDHRvdGFsX2Ftb3VudBgLIAEo'
    'CzIQLmNvbW1vbi52MS5Nb25leVILdG90YWxBbW91bnQSPQoMcGVyaW9kX3N0YXJ0GAwgASgLMh'
    'ouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFILcGVyaW9kU3RhcnQSOQoKcGVyaW9kX2VuZBgN'
    'IAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSCXBlcmlvZEVuZBI3Cglpc3N1ZWRfYX'
    'QYDiABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUghpc3N1ZWRBdBIxCgZkdWVfYXQY'
    'DyABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUgVkdWVBdBIzCgdwYWlkX2F0GBAgAS'
    'gLMhouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFIGcGFpZEF0EiIKDWxlZGdlcl90eG5faWQY'
    'ESABKAlSC2xlZGdlclR4bklkEisKBGRhdGEYEiABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydW'
    'N0UgRkYXRhEi0KBWxpbmVzGBMgAygLMhcuYmlsbGluZy52MS5JbnZvaWNlTGluZVIFbGluZXMS'
    'HQoKY29udGFjdF9pZBgUIAEoCVIJY29udGFjdElkEh8KC3NvdXJjZV90eXBlGBUgASgJUgpzb3'
    'VyY2VUeXBlEh0KCnNvdXJjZV9yZWYYFiABKAlSCXNvdXJjZVJlZhIvCgp0YXhfYW1vdW50GBcg'
    'ASgLMhAuY29tbW9uLnYxLk1vbmV5Ugl0YXhBbW91bnQSMQoLYW1vdW50X3BhaWQYGCABKAsyEC'
    '5jb21tb24udjEuTW9uZXlSCmFtb3VudFBhaWQSOQoPYW1vdW50X2NyZWRpdGVkGBkgASgLMhAu'
    'Y29tbW9uLnYxLk1vbmV5Ug5hbW91bnRDcmVkaXRlZBIsChJwYXltZW50X3Rlcm1zX2RheXMYGi'
    'ABKAVSEHBheW1lbnRUZXJtc0RheXMSHQoKaG9zdGVkX3VybBgbIAEoCVIJaG9zdGVkVXJsEi8K'
    'CHJlY2VpcHRzGBwgAygLMhMuYmlsbGluZy52MS5SZWNlaXB0UghyZWNlaXB0cxI5CgxjcmVkaX'
    'Rfbm90ZXMYHSADKAsyFi5iaWxsaW5nLnYxLkNyZWRpdE5vdGVSC2NyZWRpdE5vdGVzEiMKDWZp'
    'c2NhbF9zdGF0dXMYHiABKAlSDGZpc2NhbFN0YXR1cxIdCgpmaXNjYWxfcmVmGB8gASgJUglmaX'
    'NjYWxSZWYSGgoIb3ZlcnBhaWQYICABKAhSCG92ZXJwYWlkEjEKB2xheWF3YXkYISABKAsyFy5i'
    'aWxsaW5nLnYxLkxheWF3YXlQbGFuUgdsYXlhd2F5');

@$core.Deprecated('Use invoiceLineDescriptor instead')
const InvoiceLine$json = {
  '1': 'InvoiceLine',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'invoice_id', '3': 2, '4': 1, '5': 9, '10': 'invoiceId'},
    {'1': 'component_id', '3': 3, '4': 1, '5': 9, '10': 'componentId'},
    {'1': 'description', '3': 4, '4': 1, '5': 9, '10': 'description'},
    {'1': 'quantity', '3': 5, '4': 1, '5': 1, '10': 'quantity'},
    {
      '1': 'unit_price',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'unitPrice'
    },
    {
      '1': 'amount',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'discount_amount',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'discountAmount'
    },
    {
      '1': 'credit_amount',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'creditAmount'
    },
    {
      '1': 'net_amount',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'netAmount'
    },
    {'1': 'currency', '3': 11, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'line_type',
      '3': 12,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.InvoiceLineType',
      '10': 'lineType'
    },
    {
      '1': 'data',
      '3': 13,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {'1': 'item_type', '3': 14, '4': 1, '5': 9, '10': 'itemType'},
    {'1': 'item_ref', '3': 15, '4': 1, '5': 9, '10': 'itemRef'},
    {'1': 'tax_code', '3': 16, '4': 1, '5': 9, '10': 'taxCode'},
    {'1': 'tax_rate', '3': 17, '4': 1, '5': 9, '10': 'taxRate'},
    {
      '1': 'tax_amount',
      '3': 18,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'taxAmount'
    },
  ],
};

/// Descriptor for `InvoiceLine`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List invoiceLineDescriptor = $convert.base64Decode(
    'CgtJbnZvaWNlTGluZRIOCgJpZBgBIAEoCVICaWQSHQoKaW52b2ljZV9pZBgCIAEoCVIJaW52b2'
    'ljZUlkEiEKDGNvbXBvbmVudF9pZBgDIAEoCVILY29tcG9uZW50SWQSIAoLZGVzY3JpcHRpb24Y'
    'BCABKAlSC2Rlc2NyaXB0aW9uEhoKCHF1YW50aXR5GAUgASgBUghxdWFudGl0eRIvCgp1bml0X3'
    'ByaWNlGAYgASgLMhAuY29tbW9uLnYxLk1vbmV5Ugl1bml0UHJpY2USKAoGYW1vdW50GAcgASgL'
    'MhAuY29tbW9uLnYxLk1vbmV5UgZhbW91bnQSOQoPZGlzY291bnRfYW1vdW50GAggASgLMhAuY2'
    '9tbW9uLnYxLk1vbmV5Ug5kaXNjb3VudEFtb3VudBI1Cg1jcmVkaXRfYW1vdW50GAkgASgLMhAu'
    'Y29tbW9uLnYxLk1vbmV5UgxjcmVkaXRBbW91bnQSLwoKbmV0X2Ftb3VudBgKIAEoCzIQLmNvbW'
    '1vbi52MS5Nb25leVIJbmV0QW1vdW50EhoKCGN1cnJlbmN5GAsgASgJUghjdXJyZW5jeRI4Cgls'
    'aW5lX3R5cGUYDCABKA4yGy5iaWxsaW5nLnYxLkludm9pY2VMaW5lVHlwZVIIbGluZVR5cGUSKw'
    'oEZGF0YRgNIAEoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RSBGRhdGESGwoJaXRlbV90eXBl'
    'GA4gASgJUghpdGVtVHlwZRIZCghpdGVtX3JlZhgPIAEoCVIHaXRlbVJlZhIZCgh0YXhfY29kZR'
    'gQIAEoCVIHdGF4Q29kZRIZCgh0YXhfcmF0ZRgRIAEoCVIHdGF4UmF0ZRIvCgp0YXhfYW1vdW50'
    'GBIgASgLMhAuY29tbW9uLnYxLk1vbmV5Ugl0YXhBbW91bnQ=');

@$core.Deprecated('Use receiptDescriptor instead')
const Receipt$json = {
  '1': 'Receipt',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'receipt_number', '3': 2, '4': 1, '5': 9, '10': 'receiptNumber'},
    {'1': 'invoice_id', '3': 3, '4': 1, '5': 9, '10': 'invoiceId'},
    {'1': 'invoice_number', '3': 4, '4': 1, '5': 9, '10': 'invoiceNumber'},
    {
      '1': 'kind',
      '3': 5,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.ReceiptKind',
      '10': 'kind'
    },
    {
      '1': 'amount',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'paid_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'paidAt'
    },
    {'1': 'prompt_id', '3': 8, '4': 1, '5': 9, '10': 'promptId'},
    {
      '1': 'checkout_session_ref',
      '3': 9,
      '4': 1,
      '5': 9,
      '10': 'checkoutSessionRef'
    },
    {'1': 'reference', '3': 10, '4': 1, '5': 9, '10': 'reference'},
    {'1': 'payment_method', '3': 11, '4': 1, '5': 9, '10': 'paymentMethod'},
    {'1': 'payment_route', '3': 12, '4': 1, '5': 9, '10': 'paymentRoute'},
    {
      '1': 'ledger_transaction_id',
      '3': 13,
      '4': 1,
      '5': 9,
      '10': 'ledgerTransactionId'
    },
    {'1': 'profile_id', '3': 14, '4': 1, '5': 9, '10': 'profileId'},
    {'1': 'contact_id', '3': 15, '4': 1, '5': 9, '10': 'contactId'},
    {'1': 'hosted_url', '3': 16, '4': 1, '5': 9, '10': 'hostedUrl'},
    {
      '1': 'created_at',
      '3': 17,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'createdAt'
    },
  ],
};

/// Descriptor for `Receipt`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List receiptDescriptor = $convert.base64Decode(
    'CgdSZWNlaXB0Eg4KAmlkGAEgASgJUgJpZBIlCg5yZWNlaXB0X251bWJlchgCIAEoCVINcmVjZW'
    'lwdE51bWJlchIdCgppbnZvaWNlX2lkGAMgASgJUglpbnZvaWNlSWQSJQoOaW52b2ljZV9udW1i'
    'ZXIYBCABKAlSDWludm9pY2VOdW1iZXISKwoEa2luZBgFIAEoDjIXLmJpbGxpbmcudjEuUmVjZW'
    'lwdEtpbmRSBGtpbmQSKAoGYW1vdW50GAYgASgLMhAuY29tbW9uLnYxLk1vbmV5UgZhbW91bnQS'
    'MwoHcGFpZF9hdBgHIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSBnBhaWRBdBIbCg'
    'lwcm9tcHRfaWQYCCABKAlSCHByb21wdElkEjAKFGNoZWNrb3V0X3Nlc3Npb25fcmVmGAkgASgJ'
    'UhJjaGVja291dFNlc3Npb25SZWYSHAoJcmVmZXJlbmNlGAogASgJUglyZWZlcmVuY2USJQoOcG'
    'F5bWVudF9tZXRob2QYCyABKAlSDXBheW1lbnRNZXRob2QSIwoNcGF5bWVudF9yb3V0ZRgMIAEo'
    'CVIMcGF5bWVudFJvdXRlEjIKFWxlZGdlcl90cmFuc2FjdGlvbl9pZBgNIAEoCVITbGVkZ2VyVH'
    'JhbnNhY3Rpb25JZBIdCgpwcm9maWxlX2lkGA4gASgJUglwcm9maWxlSWQSHQoKY29udGFjdF9p'
    'ZBgPIAEoCVIJY29udGFjdElkEh0KCmhvc3RlZF91cmwYECABKAlSCWhvc3RlZFVybBI5Cgpjcm'
    'VhdGVkX2F0GBEgASgLMhouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFIJY3JlYXRlZEF0');

@$core.Deprecated('Use creditNoteDescriptor instead')
const CreditNote$json = {
  '1': 'CreditNote',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {
      '1': 'credit_note_number',
      '3': 2,
      '4': 1,
      '5': 9,
      '10': 'creditNoteNumber'
    },
    {'1': 'invoice_id', '3': 3, '4': 1, '5': 9, '10': 'invoiceId'},
    {'1': 'invoice_number', '3': 4, '4': 1, '5': 9, '10': 'invoiceNumber'},
    {'1': 'receipt_id', '3': 5, '4': 1, '5': 9, '10': 'receiptId'},
    {
      '1': 'reason',
      '3': 6,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.CreditNoteReason',
      '10': 'reason'
    },
    {
      '1': 'amount',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'tax_amount',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'taxAmount'
    },
    {'1': 'description', '3': 9, '4': 1, '5': 9, '10': 'description'},
    {'1': 'prompt_id', '3': 10, '4': 1, '5': 9, '10': 'promptId'},
    {'1': 'refund_id', '3': 11, '4': 1, '5': 9, '10': 'refundId'},
    {
      '1': 'ledger_transaction_id',
      '3': 12,
      '4': 1,
      '5': 9,
      '10': 'ledgerTransactionId'
    },
    {'1': 'hosted_url', '3': 13, '4': 1, '5': 9, '10': 'hostedUrl'},
    {
      '1': 'issued_at',
      '3': 14,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'issuedAt'
    },
  ],
};

/// Descriptor for `CreditNote`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List creditNoteDescriptor = $convert.base64Decode(
    'CgpDcmVkaXROb3RlEg4KAmlkGAEgASgJUgJpZBIsChJjcmVkaXRfbm90ZV9udW1iZXIYAiABKA'
    'lSEGNyZWRpdE5vdGVOdW1iZXISHQoKaW52b2ljZV9pZBgDIAEoCVIJaW52b2ljZUlkEiUKDmlu'
    'dm9pY2VfbnVtYmVyGAQgASgJUg1pbnZvaWNlTnVtYmVyEh0KCnJlY2VpcHRfaWQYBSABKAlSCX'
    'JlY2VpcHRJZBI0CgZyZWFzb24YBiABKA4yHC5iaWxsaW5nLnYxLkNyZWRpdE5vdGVSZWFzb25S'
    'BnJlYXNvbhIoCgZhbW91bnQYByABKAsyEC5jb21tb24udjEuTW9uZXlSBmFtb3VudBIvCgp0YX'
    'hfYW1vdW50GAggASgLMhAuY29tbW9uLnYxLk1vbmV5Ugl0YXhBbW91bnQSIAoLZGVzY3JpcHRp'
    'b24YCSABKAlSC2Rlc2NyaXB0aW9uEhsKCXByb21wdF9pZBgKIAEoCVIIcHJvbXB0SWQSGwoJcm'
    'VmdW5kX2lkGAsgASgJUghyZWZ1bmRJZBIyChVsZWRnZXJfdHJhbnNhY3Rpb25faWQYDCABKAlS'
    'E2xlZGdlclRyYW5zYWN0aW9uSWQSHQoKaG9zdGVkX3VybBgNIAEoCVIJaG9zdGVkVXJsEjcKCW'
    'lzc3VlZF9hdBgOIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSCGlzc3VlZEF0');

@$core.Deprecated('Use creditGrantDescriptor instead')
const CreditGrant$json = {
  '1': 'CreditGrant',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'profile_id', '3': 2, '4': 1, '5': 9, '10': 'profileId'},
    {'1': 'name', '3': 3, '4': 1, '5': 9, '10': 'name'},
    {
      '1': 'original_amount',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'originalAmount'
    },
    {
      '1': 'remaining_amount',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'remainingAmount'
    },
    {'1': 'currency', '3': 6, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'expires_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'expiresAt'
    },
    {'1': 'priority', '3': 8, '4': 1, '5': 5, '10': 'priority'},
    {
      '1': 'data',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreditGrant`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List creditGrantDescriptor = $convert.base64Decode(
    'CgtDcmVkaXRHcmFudBIOCgJpZBgBIAEoCVICaWQSHQoKcHJvZmlsZV9pZBgCIAEoCVIJcHJvZm'
    'lsZUlkEhIKBG5hbWUYAyABKAlSBG5hbWUSOQoPb3JpZ2luYWxfYW1vdW50GAQgASgLMhAuY29t'
    'bW9uLnYxLk1vbmV5Ug5vcmlnaW5hbEFtb3VudBI7ChByZW1haW5pbmdfYW1vdW50GAUgASgLMh'
    'AuY29tbW9uLnYxLk1vbmV5Ug9yZW1haW5pbmdBbW91bnQSGgoIY3VycmVuY3kYBiABKAlSCGN1'
    'cnJlbmN5EjkKCmV4cGlyZXNfYXQYByABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUg'
    'lleHBpcmVzQXQSGgoIcHJpb3JpdHkYCCABKAVSCHByaW9yaXR5EisKBGRhdGEYCSABKAsyFy5n'
    'b29nbGUucHJvdG9idWYuU3RydWN0UgRkYXRh');

@$core.Deprecated('Use billingRunDescriptor instead')
const BillingRun$json = {
  '1': 'BillingRun',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'subscription_id', '3': 2, '4': 1, '5': 9, '10': 'subscriptionId'},
    {'1': 'profile_id', '3': 3, '4': 1, '5': 9, '10': 'profileId'},
    {
      '1': 'catalog_version_id',
      '3': 4,
      '4': 1,
      '5': 9,
      '10': 'catalogVersionId'
    },
    {
      '1': 'state',
      '3': 5,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.BillingRunState',
      '10': 'state'
    },
    {
      '1': 'period_start',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodStart'
    },
    {
      '1': 'period_end',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodEnd'
    },
    {
      '1': 'started_at',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startedAt'
    },
    {
      '1': 'completed_at',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'completedAt'
    },
    {
      '1': 'failed_at',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'failedAt'
    },
    {'1': 'error_message', '3': 11, '4': 1, '5': 9, '10': 'errorMessage'},
    {'1': 'invoice_id', '3': 12, '4': 1, '5': 9, '10': 'invoiceId'},
    {
      '1': 'data',
      '3': 13,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `BillingRun`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List billingRunDescriptor = $convert.base64Decode(
    'CgpCaWxsaW5nUnVuEg4KAmlkGAEgASgJUgJpZBInCg9zdWJzY3JpcHRpb25faWQYAiABKAlSDn'
    'N1YnNjcmlwdGlvbklkEh0KCnByb2ZpbGVfaWQYAyABKAlSCXByb2ZpbGVJZBIsChJjYXRhbG9n'
    'X3ZlcnNpb25faWQYBCABKAlSEGNhdGFsb2dWZXJzaW9uSWQSMQoFc3RhdGUYBSABKA4yGy5iaW'
    'xsaW5nLnYxLkJpbGxpbmdSdW5TdGF0ZVIFc3RhdGUSPQoMcGVyaW9kX3N0YXJ0GAYgASgLMhou'
    'Z29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFILcGVyaW9kU3RhcnQSOQoKcGVyaW9kX2VuZBgHIA'
    'EoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSCXBlcmlvZEVuZBI5CgpzdGFydGVkX2F0'
    'GAggASgLMhouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFIJc3RhcnRlZEF0Ej0KDGNvbXBsZX'
    'RlZF9hdBgJIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSC2NvbXBsZXRlZEF0EjcK'
    'CWZhaWxlZF9hdBgKIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSCGZhaWxlZEF0Ei'
    'MKDWVycm9yX21lc3NhZ2UYCyABKAlSDGVycm9yTWVzc2FnZRIdCgppbnZvaWNlX2lkGAwgASgJ'
    'UglpbnZvaWNlSWQSKwoEZGF0YRgNIAEoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RSBGRhdG'
    'E=');

@$core.Deprecated('Use discountDescriptor instead')
const Discount$json = {
  '1': 'Discount',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '10': 'id'},
    {'1': 'name', '3': 2, '4': 1, '5': 9, '10': 'name'},
    {
      '1': 'discount_type',
      '3': 3,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.DiscountType',
      '10': 'discountType'
    },
    {'1': 'value', '3': 4, '4': 1, '5': 1, '10': 'value'},
    {'1': 'currency', '3': 5, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'applicable_to',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'applicableTo'
    },
    {
      '1': 'start_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startAt'
    },
    {
      '1': 'end_at',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'endAt'
    },
    {'1': 'max_applications', '3': 9, '4': 1, '5': 5, '10': 'maxApplications'},
    {
      '1': 'data',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `Discount`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List discountDescriptor = $convert.base64Decode(
    'CghEaXNjb3VudBIOCgJpZBgBIAEoCVICaWQSEgoEbmFtZRgCIAEoCVIEbmFtZRI9Cg1kaXNjb3'
    'VudF90eXBlGAMgASgOMhguYmlsbGluZy52MS5EaXNjb3VudFR5cGVSDGRpc2NvdW50VHlwZRIU'
    'CgV2YWx1ZRgEIAEoAVIFdmFsdWUSGgoIY3VycmVuY3kYBSABKAlSCGN1cnJlbmN5EjwKDWFwcG'
    'xpY2FibGVfdG8YBiABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydWN0UgxhcHBsaWNhYmxlVG8S'
    'NQoIc3RhcnRfYXQYByABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUgdzdGFydEF0Ej'
    'EKBmVuZF9hdBgIIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSBWVuZEF0EikKEG1h'
    'eF9hcHBsaWNhdGlvbnMYCSABKAVSD21heEFwcGxpY2F0aW9ucxIrCgRkYXRhGAogASgLMhcuZ2'
    '9vZ2xlLnByb3RvYnVmLlN0cnVjdFIEZGF0YQ==');

@$core.Deprecated('Use createCatalogVersionRequestDescriptor instead')
const CreateCatalogVersionRequest$json = {
  '1': 'CreateCatalogVersionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'catalog_id', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'catalogId'},
    {'1': 'name', '3': 3, '4': 1, '5': 9, '8': {}, '10': 'name'},
    {'1': 'currency', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'currency'},
    {
      '1': 'data',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateCatalogVersionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createCatalogVersionRequestDescriptor = $convert.base64Decode(
    'ChtDcmVhdGVDYXRhbG9nVmVyc2lvblJlcXVlc3QSLgoCaWQYASABKAlCHrpIG9gBAXIWEAMYKD'
    'IQWzAtOWEtel8tXXszLDQwfVICaWQSJgoKY2F0YWxvZ19pZBgCIAEoCUIHukgEcgIQAVIJY2F0'
    'YWxvZ0lkEhsKBG5hbWUYAyABKAlCB7pIBHICEAFSBG5hbWUSIwoIY3VycmVuY3kYBCABKAlCB7'
    'pIBHICEANSCGN1cnJlbmN5EisKBGRhdGEYBSABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydWN0'
    'UgRkYXRh');

@$core.Deprecated('Use createCatalogVersionResponseDescriptor instead')
const CreateCatalogVersionResponse$json = {
  '1': 'CreateCatalogVersionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CatalogVersion',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateCatalogVersionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createCatalogVersionResponseDescriptor =
    $convert.base64Decode(
        'ChxDcmVhdGVDYXRhbG9nVmVyc2lvblJlc3BvbnNlEi4KBGRhdGEYASABKAsyGi5iaWxsaW5nLn'
        'YxLkNhdGFsb2dWZXJzaW9uUgRkYXRh');

@$core.Deprecated('Use getCatalogVersionRequestDescriptor instead')
const GetCatalogVersionRequest$json = {
  '1': 'GetCatalogVersionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetCatalogVersionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCatalogVersionRequestDescriptor =
    $convert.base64Decode(
        'ChhHZXRDYXRhbG9nVmVyc2lvblJlcXVlc3QSKwoCaWQYASABKAlCG7pIGHIWEAMYKDIQWzAtOW'
        'Etel8tXXszLDQwfVICaWQ=');

@$core.Deprecated('Use getCatalogVersionResponseDescriptor instead')
const GetCatalogVersionResponse$json = {
  '1': 'GetCatalogVersionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CatalogVersion',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetCatalogVersionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCatalogVersionResponseDescriptor =
    $convert.base64Decode(
        'ChlHZXRDYXRhbG9nVmVyc2lvblJlc3BvbnNlEi4KBGRhdGEYASABKAsyGi5iaWxsaW5nLnYxLk'
        'NhdGFsb2dWZXJzaW9uUgRkYXRh');

@$core.Deprecated('Use publishCatalogVersionRequestDescriptor instead')
const PublishCatalogVersionRequest$json = {
  '1': 'PublishCatalogVersionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {
      '1': 'effective_at',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'effectiveAt'
    },
  ],
};

/// Descriptor for `PublishCatalogVersionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List publishCatalogVersionRequestDescriptor =
    $convert.base64Decode(
        'ChxQdWJsaXNoQ2F0YWxvZ1ZlcnNpb25SZXF1ZXN0EisKAmlkGAEgASgJQhu6SBhyFhADGCgyEF'
        'swLTlhLXpfLV17Myw0MH1SAmlkEj0KDGVmZmVjdGl2ZV9hdBgCIAEoCzIaLmdvb2dsZS5wcm90'
        'b2J1Zi5UaW1lc3RhbXBSC2VmZmVjdGl2ZUF0');

@$core.Deprecated('Use publishCatalogVersionResponseDescriptor instead')
const PublishCatalogVersionResponse$json = {
  '1': 'PublishCatalogVersionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CatalogVersion',
      '10': 'data'
    },
  ],
};

/// Descriptor for `PublishCatalogVersionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List publishCatalogVersionResponseDescriptor =
    $convert.base64Decode(
        'Ch1QdWJsaXNoQ2F0YWxvZ1ZlcnNpb25SZXNwb25zZRIuCgRkYXRhGAEgASgLMhouYmlsbGluZy'
        '52MS5DYXRhbG9nVmVyc2lvblIEZGF0YQ==');

@$core.Deprecated('Use searchCatalogVersionsResponseDescriptor instead')
const SearchCatalogVersionsResponse$json = {
  '1': 'SearchCatalogVersionsResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.CatalogVersion',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchCatalogVersionsResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchCatalogVersionsResponseDescriptor =
    $convert.base64Decode(
        'Ch1TZWFyY2hDYXRhbG9nVmVyc2lvbnNSZXNwb25zZRIuCgRkYXRhGAEgAygLMhouYmlsbGluZy'
        '52MS5DYXRhbG9nVmVyc2lvblIEZGF0YQ==');

@$core.Deprecated('Use createPlanRequestDescriptor instead')
const CreatePlanRequest$json = {
  '1': 'CreatePlanRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {
      '1': 'catalog_version_id',
      '3': 2,
      '4': 1,
      '5': 9,
      '8': {},
      '10': 'catalogVersionId'
    },
    {'1': 'external_id', '3': 3, '4': 1, '5': 9, '10': 'externalId'},
    {'1': 'name', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'name'},
    {'1': 'description', '3': 5, '4': 1, '5': 9, '10': 'description'},
    {
      '1': 'data',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreatePlanRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createPlanRequestDescriptor = $convert.base64Decode(
    'ChFDcmVhdGVQbGFuUmVxdWVzdBIuCgJpZBgBIAEoCUIeukgb2AEBchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZBI1ChJjYXRhbG9nX3ZlcnNpb25faWQYAiABKAlCB7pIBHICEAFSEGNhdGFs'
    'b2dWZXJzaW9uSWQSHwoLZXh0ZXJuYWxfaWQYAyABKAlSCmV4dGVybmFsSWQSGwoEbmFtZRgEIA'
    'EoCUIHukgEcgIQAVIEbmFtZRIgCgtkZXNjcmlwdGlvbhgFIAEoCVILZGVzY3JpcHRpb24SKwoE'
    'ZGF0YRgGIAEoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RSBGRhdGE=');

@$core.Deprecated('Use createPlanResponseDescriptor instead')
const CreatePlanResponse$json = {
  '1': 'CreatePlanResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Plan',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreatePlanResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createPlanResponseDescriptor = $convert.base64Decode(
    'ChJDcmVhdGVQbGFuUmVzcG9uc2USJAoEZGF0YRgBIAEoCzIQLmJpbGxpbmcudjEuUGxhblIEZG'
    'F0YQ==');

@$core.Deprecated('Use createComponentRequestDescriptor instead')
const CreateComponentRequest$json = {
  '1': 'CreateComponentRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'plan_id', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'planId'},
    {'1': 'external_id', '3': 3, '4': 1, '5': 9, '10': 'externalId'},
    {'1': 'name', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'name'},
    {'1': 'metric_key', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'metricKey'},
    {
      '1': 'pricing_model',
      '3': 6,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.PricingModel',
      '10': 'pricingModel'
    },
    {
      '1': 'aggregation_type',
      '3': 7,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.AggregationType',
      '10': 'aggregationType'
    },
    {'1': 'unit_name', '3': 8, '4': 1, '5': 9, '10': 'unitName'},
    {
      '1': 'free_quantity',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'freeQuantity'
    },
    {
      '1': 'minimum_charge',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'minimumCharge'
    },
    {
      '1': 'data',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateComponentRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createComponentRequestDescriptor = $convert.base64Decode(
    'ChZDcmVhdGVDb21wb25lbnRSZXF1ZXN0Ei4KAmlkGAEgASgJQh66SBvYAQFyFhADGCgyEFswLT'
    'lhLXpfLV17Myw0MH1SAmlkEiAKB3BsYW5faWQYAiABKAlCB7pIBHICEAFSBnBsYW5JZBIfCgtl'
    'eHRlcm5hbF9pZBgDIAEoCVIKZXh0ZXJuYWxJZBIbCgRuYW1lGAQgASgJQge6SARyAhABUgRuYW'
    '1lEiYKCm1ldHJpY19rZXkYBSABKAlCB7pIBHICEAFSCW1ldHJpY0tleRI9Cg1wcmljaW5nX21v'
    'ZGVsGAYgASgOMhguYmlsbGluZy52MS5QcmljaW5nTW9kZWxSDHByaWNpbmdNb2RlbBJGChBhZ2'
    'dyZWdhdGlvbl90eXBlGAcgASgOMhsuYmlsbGluZy52MS5BZ2dyZWdhdGlvblR5cGVSD2FnZ3Jl'
    'Z2F0aW9uVHlwZRIbCgl1bml0X25hbWUYCCABKAlSCHVuaXROYW1lEjUKDWZyZWVfcXVhbnRpdH'
    'kYCSABKAsyEC5jb21tb24udjEuTW9uZXlSDGZyZWVRdWFudGl0eRI3Cg5taW5pbXVtX2NoYXJn'
    'ZRgKIAEoCzIQLmNvbW1vbi52MS5Nb25leVINbWluaW11bUNoYXJnZRIrCgRkYXRhGAsgASgLMh'
    'cuZ29vZ2xlLnByb3RvYnVmLlN0cnVjdFIEZGF0YQ==');

@$core.Deprecated('Use createComponentResponseDescriptor instead')
const CreateComponentResponse$json = {
  '1': 'CreateComponentResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Component',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateComponentResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createComponentResponseDescriptor =
    $convert.base64Decode(
        'ChdDcmVhdGVDb21wb25lbnRSZXNwb25zZRIpCgRkYXRhGAEgASgLMhUuYmlsbGluZy52MS5Db2'
        '1wb25lbnRSBGRhdGE=');

@$core.Deprecated('Use createTierRequestDescriptor instead')
const CreateTierRequest$json = {
  '1': 'CreateTierRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'component_id', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'componentId'},
    {'1': 'sort_order', '3': 3, '4': 1, '5': 5, '10': 'sortOrder'},
    {
      '1': 'lower_bound',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'lowerBound'
    },
    {
      '1': 'upper_bound',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'upperBound'
    },
    {
      '1': 'unit_price',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'unitPrice'
    },
    {
      '1': 'flat_fee',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'flatFee'
    },
  ],
};

/// Descriptor for `CreateTierRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createTierRequestDescriptor = $convert.base64Decode(
    'ChFDcmVhdGVUaWVyUmVxdWVzdBIuCgJpZBgBIAEoCUIeukgb2AEBchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZBIqCgxjb21wb25lbnRfaWQYAiABKAlCB7pIBHICEAFSC2NvbXBvbmVudElk'
    'Eh0KCnNvcnRfb3JkZXIYAyABKAVSCXNvcnRPcmRlchIxCgtsb3dlcl9ib3VuZBgEIAEoCzIQLm'
    'NvbW1vbi52MS5Nb25leVIKbG93ZXJCb3VuZBIxCgt1cHBlcl9ib3VuZBgFIAEoCzIQLmNvbW1v'
    'bi52MS5Nb25leVIKdXBwZXJCb3VuZBIvCgp1bml0X3ByaWNlGAYgASgLMhAuY29tbW9uLnYxLk'
    '1vbmV5Ugl1bml0UHJpY2USKwoIZmxhdF9mZWUYByABKAsyEC5jb21tb24udjEuTW9uZXlSB2Zs'
    'YXRGZWU=');

@$core.Deprecated('Use createTierResponseDescriptor instead')
const CreateTierResponse$json = {
  '1': 'CreateTierResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Tier',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateTierResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createTierResponseDescriptor = $convert.base64Decode(
    'ChJDcmVhdGVUaWVyUmVzcG9uc2USJAoEZGF0YRgBIAEoCzIQLmJpbGxpbmcudjEuVGllclIEZG'
    'F0YQ==');

@$core.Deprecated('Use createSubscriptionRequestDescriptor instead')
const CreateSubscriptionRequest$json = {
  '1': 'CreateSubscriptionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'profile_id', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'profileId'},
    {
      '1': 'catalog_version_id',
      '3': 3,
      '4': 1,
      '5': 9,
      '8': {},
      '10': 'catalogVersionId'
    },
    {'1': 'plan_id', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'planId'},
    {
      '1': 'start_at',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startAt'
    },
    {
      '1': 'billing_anchor',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'billingAnchor'
    },
    {'1': 'currency', '3': 7, '4': 1, '5': 9, '8': {}, '10': 'currency'},
    {
      '1': 'data',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateSubscriptionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createSubscriptionRequestDescriptor = $convert.base64Decode(
    'ChlDcmVhdGVTdWJzY3JpcHRpb25SZXF1ZXN0Ei4KAmlkGAEgASgJQh66SBvYAQFyFhADGCgyEF'
    'swLTlhLXpfLV17Myw0MH1SAmlkEiYKCnByb2ZpbGVfaWQYAiABKAlCB7pIBHICEAFSCXByb2Zp'
    'bGVJZBI1ChJjYXRhbG9nX3ZlcnNpb25faWQYAyABKAlCB7pIBHICEAFSEGNhdGFsb2dWZXJzaW'
    '9uSWQSIAoHcGxhbl9pZBgEIAEoCUIHukgEcgIQAVIGcGxhbklkEjUKCHN0YXJ0X2F0GAUgASgL'
    'MhouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFIHc3RhcnRBdBJBCg5iaWxsaW5nX2FuY2hvch'
    'gGIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSDWJpbGxpbmdBbmNob3ISIwoIY3Vy'
    'cmVuY3kYByABKAlCB7pIBHICEANSCGN1cnJlbmN5EisKBGRhdGEYCCABKAsyFy5nb29nbGUucH'
    'JvdG9idWYuU3RydWN0UgRkYXRh');

@$core.Deprecated('Use createSubscriptionResponseDescriptor instead')
const CreateSubscriptionResponse$json = {
  '1': 'CreateSubscriptionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Subscription',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateSubscriptionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createSubscriptionResponseDescriptor =
    $convert.base64Decode(
        'ChpDcmVhdGVTdWJzY3JpcHRpb25SZXNwb25zZRIsCgRkYXRhGAEgASgLMhguYmlsbGluZy52MS'
        '5TdWJzY3JpcHRpb25SBGRhdGE=');

@$core.Deprecated('Use getSubscriptionRequestDescriptor instead')
const GetSubscriptionRequest$json = {
  '1': 'GetSubscriptionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetSubscriptionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getSubscriptionRequestDescriptor =
    $convert.base64Decode(
        'ChZHZXRTdWJzY3JpcHRpb25SZXF1ZXN0EisKAmlkGAEgASgJQhu6SBhyFhADGCgyEFswLTlhLX'
        'pfLV17Myw0MH1SAmlk');

@$core.Deprecated('Use getSubscriptionResponseDescriptor instead')
const GetSubscriptionResponse$json = {
  '1': 'GetSubscriptionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Subscription',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetSubscriptionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getSubscriptionResponseDescriptor =
    $convert.base64Decode(
        'ChdHZXRTdWJzY3JpcHRpb25SZXNwb25zZRIsCgRkYXRhGAEgASgLMhguYmlsbGluZy52MS5TdW'
        'JzY3JpcHRpb25SBGRhdGE=');

@$core.Deprecated('Use cancelSubscriptionRequestDescriptor instead')
const CancelSubscriptionRequest$json = {
  '1': 'CancelSubscriptionRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `CancelSubscriptionRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List cancelSubscriptionRequestDescriptor =
    $convert.base64Decode(
        'ChlDYW5jZWxTdWJzY3JpcHRpb25SZXF1ZXN0EisKAmlkGAEgASgJQhu6SBhyFhADGCgyEFswLT'
        'lhLXpfLV17Myw0MH1SAmlk');

@$core.Deprecated('Use cancelSubscriptionResponseDescriptor instead')
const CancelSubscriptionResponse$json = {
  '1': 'CancelSubscriptionResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Subscription',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CancelSubscriptionResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List cancelSubscriptionResponseDescriptor =
    $convert.base64Decode(
        'ChpDYW5jZWxTdWJzY3JpcHRpb25SZXNwb25zZRIsCgRkYXRhGAEgASgLMhguYmlsbGluZy52MS'
        '5TdWJzY3JpcHRpb25SBGRhdGE=');

@$core.Deprecated('Use listSubscriptionsRequestDescriptor instead')
const ListSubscriptionsRequest$json = {
  '1': 'ListSubscriptionsRequest',
  '2': [
    {'1': 'profile_id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'profileId'},
  ],
};

/// Descriptor for `ListSubscriptionsRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List listSubscriptionsRequestDescriptor =
    $convert.base64Decode(
        'ChhMaXN0U3Vic2NyaXB0aW9uc1JlcXVlc3QSJgoKcHJvZmlsZV9pZBgBIAEoCUIHukgEcgIQAV'
        'IJcHJvZmlsZUlk');

@$core.Deprecated('Use listSubscriptionsResponseDescriptor instead')
const ListSubscriptionsResponse$json = {
  '1': 'ListSubscriptionsResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Subscription',
      '10': 'data'
    },
  ],
};

/// Descriptor for `ListSubscriptionsResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List listSubscriptionsResponseDescriptor =
    $convert.base64Decode(
        'ChlMaXN0U3Vic2NyaXB0aW9uc1Jlc3BvbnNlEiwKBGRhdGEYASADKAsyGC5iaWxsaW5nLnYxLl'
        'N1YnNjcmlwdGlvblIEZGF0YQ==');

@$core.Deprecated('Use ingestUsageEventRequestDescriptor instead')
const IngestUsageEventRequest$json = {
  '1': 'IngestUsageEventRequest',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.UsageEvent',
      '10': 'data'
    },
  ],
};

/// Descriptor for `IngestUsageEventRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List ingestUsageEventRequestDescriptor =
    $convert.base64Decode(
        'ChdJbmdlc3RVc2FnZUV2ZW50UmVxdWVzdBIqCgRkYXRhGAEgAygLMhYuYmlsbGluZy52MS5Vc2'
        'FnZUV2ZW50UgRkYXRh');

@$core.Deprecated('Use ingestUsageEventResponseDescriptor instead')
const IngestUsageEventResponse$json = {
  '1': 'IngestUsageEventResponse',
  '2': [
    {'1': 'data', '3': 1, '4': 3, '5': 9, '10': 'data'},
  ],
};

/// Descriptor for `IngestUsageEventResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List ingestUsageEventResponseDescriptor =
    $convert.base64Decode(
        'ChhJbmdlc3RVc2FnZUV2ZW50UmVzcG9uc2USEgoEZGF0YRgBIAMoCVIEZGF0YQ==');

@$core.Deprecated('Use searchUsageEventsResponseDescriptor instead')
const SearchUsageEventsResponse$json = {
  '1': 'SearchUsageEventsResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.UsageEvent',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchUsageEventsResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchUsageEventsResponseDescriptor =
    $convert.base64Decode(
        'ChlTZWFyY2hVc2FnZUV2ZW50c1Jlc3BvbnNlEioKBGRhdGEYASADKAsyFi5iaWxsaW5nLnYxLl'
        'VzYWdlRXZlbnRSBGRhdGE=');

@$core.Deprecated('Use runBillingRequestDescriptor instead')
const RunBillingRequest$json = {
  '1': 'RunBillingRequest',
  '2': [
    {
      '1': 'subscription_id',
      '3': 1,
      '4': 1,
      '5': 9,
      '8': {},
      '10': 'subscriptionId'
    },
    {
      '1': 'period_start',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodStart'
    },
    {
      '1': 'period_end',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'periodEnd'
    },
  ],
};

/// Descriptor for `RunBillingRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List runBillingRequestDescriptor = $convert.base64Decode(
    'ChFSdW5CaWxsaW5nUmVxdWVzdBIwCg9zdWJzY3JpcHRpb25faWQYASABKAlCB7pIBHICEAFSDn'
    'N1YnNjcmlwdGlvbklkEj0KDHBlcmlvZF9zdGFydBgCIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5U'
    'aW1lc3RhbXBSC3BlcmlvZFN0YXJ0EjkKCnBlcmlvZF9lbmQYAyABKAsyGi5nb29nbGUucHJvdG'
    '9idWYuVGltZXN0YW1wUglwZXJpb2RFbmQ=');

@$core.Deprecated('Use runBillingResponseDescriptor instead')
const RunBillingResponse$json = {
  '1': 'RunBillingResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.BillingRun',
      '10': 'data'
    },
  ],
};

/// Descriptor for `RunBillingResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List runBillingResponseDescriptor = $convert.base64Decode(
    'ChJSdW5CaWxsaW5nUmVzcG9uc2USKgoEZGF0YRgBIAEoCzIWLmJpbGxpbmcudjEuQmlsbGluZ1'
    'J1blIEZGF0YQ==');

@$core.Deprecated('Use getBillingRunRequestDescriptor instead')
const GetBillingRunRequest$json = {
  '1': 'GetBillingRunRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetBillingRunRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getBillingRunRequestDescriptor = $convert.base64Decode(
    'ChRHZXRCaWxsaW5nUnVuUmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZA==');

@$core.Deprecated('Use getBillingRunResponseDescriptor instead')
const GetBillingRunResponse$json = {
  '1': 'GetBillingRunResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.BillingRun',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetBillingRunResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getBillingRunResponseDescriptor = $convert.base64Decode(
    'ChVHZXRCaWxsaW5nUnVuUmVzcG9uc2USKgoEZGF0YRgBIAEoCzIWLmJpbGxpbmcudjEuQmlsbG'
    'luZ1J1blIEZGF0YQ==');

@$core.Deprecated('Use getInvoiceRequestDescriptor instead')
const GetInvoiceRequest$json = {
  '1': 'GetInvoiceRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetInvoiceRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getInvoiceRequestDescriptor = $convert.base64Decode(
    'ChFHZXRJbnZvaWNlUmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy1dez'
    'MsNDB9UgJpZA==');

@$core.Deprecated('Use getInvoiceResponseDescriptor instead')
const GetInvoiceResponse$json = {
  '1': 'GetInvoiceResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetInvoiceResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getInvoiceResponseDescriptor = $convert.base64Decode(
    'ChJHZXRJbnZvaWNlUmVzcG9uc2USJwoEZGF0YRgBIAEoCzITLmJpbGxpbmcudjEuSW52b2ljZV'
    'IEZGF0YQ==');

@$core.Deprecated('Use issueInvoiceRequestDescriptor instead')
const IssueInvoiceRequest$json = {
  '1': 'IssueInvoiceRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `IssueInvoiceRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List issueInvoiceRequestDescriptor = $convert.base64Decode(
    'ChNJc3N1ZUludm9pY2VSZXF1ZXN0EisKAmlkGAEgASgJQhu6SBhyFhADGCgyEFswLTlhLXpfLV'
    '17Myw0MH1SAmlk');

@$core.Deprecated('Use issueInvoiceResponseDescriptor instead')
const IssueInvoiceResponse$json = {
  '1': 'IssueInvoiceResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
  ],
};

/// Descriptor for `IssueInvoiceResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List issueInvoiceResponseDescriptor = $convert.base64Decode(
    'ChRJc3N1ZUludm9pY2VSZXNwb25zZRInCgRkYXRhGAEgASgLMhMuYmlsbGluZy52MS5JbnZvaW'
    'NlUgRkYXRh');

@$core.Deprecated('Use voidInvoiceRequestDescriptor instead')
const VoidInvoiceRequest$json = {
  '1': 'VoidInvoiceRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `VoidInvoiceRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List voidInvoiceRequestDescriptor = $convert.base64Decode(
    'ChJWb2lkSW52b2ljZVJlcXVlc3QSKwoCaWQYASABKAlCG7pIGHIWEAMYKDIQWzAtOWEtel8tXX'
    'szLDQwfVICaWQ=');

@$core.Deprecated('Use voidInvoiceResponseDescriptor instead')
const VoidInvoiceResponse$json = {
  '1': 'VoidInvoiceResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
  ],
};

/// Descriptor for `VoidInvoiceResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List voidInvoiceResponseDescriptor = $convert.base64Decode(
    'ChNWb2lkSW52b2ljZVJlc3BvbnNlEicKBGRhdGEYASABKAsyEy5iaWxsaW5nLnYxLkludm9pY2'
    'VSBGRhdGE=');

@$core.Deprecated('Use recordPaymentRequestDescriptor instead')
const RecordPaymentRequest$json = {
  '1': 'RecordPaymentRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {
      '1': 'kind',
      '3': 2,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.ReceiptKind',
      '8': {},
      '10': 'kind'
    },
    {
      '1': 'amount',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'amount'
    },
    {
      '1': 'checkout_session_ref',
      '3': 4,
      '4': 1,
      '5': 9,
      '8': {},
      '10': 'checkoutSessionRef'
    },
    {'1': 'prompt_id', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'promptId'},
    {'1': 'reference', '3': 6, '4': 1, '5': 9, '8': {}, '10': 'reference'},
    {
      '1': 'paid_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'paidAt'
    },
    {
      '1': 'payment_method',
      '3': 8,
      '4': 1,
      '5': 9,
      '8': {},
      '10': 'paymentMethod'
    },
  ],
  '7': {},
};

/// Descriptor for `RecordPaymentRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List recordPaymentRequestDescriptor = $convert.base64Decode(
    'ChRSZWNvcmRQYXltZW50UmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZBI1CgRraW5kGAIgASgOMhcuYmlsbGluZy52MS5SZWNlaXB0S2luZEIIukgF'
    'ggECEAFSBGtpbmQSoAEKBmFtb3VudBgDIAEoCzIQLmNvbW1vbi52MS5Nb25leUJ2ukhzugFwCh'
    '5yZWNvcmRfcGF5bWVudC5hbW91bnRfcG9zaXRpdmUSF2Ftb3VudCBtdXN0IGJlIHBvc2l0aXZl'
    'GjV0aGlzLnVuaXRzID4gMCB8fCAodGhpcy51bml0cyA9PSAwICYmIHRoaXMubmFub3MgPiAwKV'
    'IGYW1vdW50EjkKFGNoZWNrb3V0X3Nlc3Npb25fcmVmGAQgASgJQge6SARyAhhkUhJjaGVja291'
    'dFNlc3Npb25SZWYSJAoJcHJvbXB0X2lkGAUgASgJQge6SARyAhhkUghwcm9tcHRJZBIlCglyZW'
    'ZlcmVuY2UYBiABKAlCB7pIBHICGGRSCXJlZmVyZW5jZRIzCgdwYWlkX2F0GAcgASgLMhouZ29v'
    'Z2xlLnByb3RvYnVmLlRpbWVzdGFtcFIGcGFpZEF0Ei4KDnBheW1lbnRfbWV0aG9kGAggASgJQg'
    'e6SARyAhgyUg1wYXltZW50TWV0aG9kOp8EukibBBqYBAoacmVjb3JkX3BheW1lbnQua2luZF9m'
    'aWVsZHMSwgFhIHBsYXRmb3JtIHBheW1lbnQgbmFtZXMgZXhhY3RseSBvbmUgb2YgY2hlY2tvdX'
    'Rfc2Vzc2lvbl9yZWYgb3IgcHJvbXB0X2lkIGFuZCBubyByZWZlcmVuY2U7IGEgcmVjb3JkZWQg'
    'cGF5bWVudCBuZWVkcyBhIHJlZmVyZW5jZSBhbmQgbm8gcGxhdGZvcm0gcmVmczsgYW4gdW5zcG'
    'VjaWZpZWQga2luZCB0YWtlcyBubyBwYXltZW50IGZpZWxkcxq0AnRoaXMua2luZCA9PSAxID8g'
    'KCh0aGlzLmNoZWNrb3V0X3Nlc3Npb25fcmVmICE9ICcnKSAhPSAodGhpcy5wcm9tcHRfaWQgIT'
    '0gJycpICYmIHRoaXMucmVmZXJlbmNlID09ICcnKSA6IHRoaXMua2luZCA9PSAyID8gKHRoaXMu'
    'cmVmZXJlbmNlICE9ICcnICYmIHRoaXMuY2hlY2tvdXRfc2Vzc2lvbl9yZWYgPT0gJycgJiYgdG'
    'hpcy5wcm9tcHRfaWQgPT0gJycpIDogKHRoaXMuY2hlY2tvdXRfc2Vzc2lvbl9yZWYgPT0gJycg'
    'JiYgdGhpcy5wcm9tcHRfaWQgPT0gJycgJiYgdGhpcy5yZWZlcmVuY2UgPT0gJycgJiYgIWhhcy'
    'h0aGlzLmFtb3VudCkp');

@$core.Deprecated('Use recordPaymentResponseDescriptor instead')
const RecordPaymentResponse$json = {
  '1': 'RecordPaymentResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
    {
      '1': 'receipt',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Receipt',
      '10': 'receipt'
    },
  ],
};

/// Descriptor for `RecordPaymentResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List recordPaymentResponseDescriptor = $convert.base64Decode(
    'ChVSZWNvcmRQYXltZW50UmVzcG9uc2USJwoEZGF0YRgBIAEoCzITLmJpbGxpbmcudjEuSW52b2'
    'ljZVIEZGF0YRItCgdyZWNlaXB0GAIgASgLMhMuYmlsbGluZy52MS5SZWNlaXB0UgdyZWNlaXB0');

@$core.Deprecated('Use createInvoiceLineDescriptor instead')
const CreateInvoiceLine$json = {
  '1': 'CreateInvoiceLine',
  '2': [
    {'1': 'description', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'description'},
    {'1': 'quantity', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'quantity'},
    {
      '1': 'unit_price',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'unitPrice'
    },
    {
      '1': 'discount_amount',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'discountAmount'
    },
    {'1': 'item_type', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'itemType'},
    {'1': 'item_ref', '3': 6, '4': 1, '5': 9, '8': {}, '10': 'itemRef'},
    {'1': 'tax_code', '3': 7, '4': 1, '5': 9, '8': {}, '10': 'taxCode'},
    {'1': 'tax_rate', '3': 8, '4': 1, '5': 9, '8': {}, '10': 'taxRate'},
    {'1': 'tax_inclusive', '3': 9, '4': 1, '5': 8, '10': 'taxInclusive'},
    {
      '1': 'data',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateInvoiceLine`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createInvoiceLineDescriptor = $convert.base64Decode(
    'ChFDcmVhdGVJbnZvaWNlTGluZRIsCgtkZXNjcmlwdGlvbhgBIAEoCUIKukgHcgUQARj0A1ILZG'
    'VzY3JpcHRpb24SnwEKCHF1YW50aXR5GAIgASgJQoIBukh/ugFcCh5pbnZvaWNlX2xpbmUucXVh'
    'bnRpdHlfcG9zaXRpdmUSG3F1YW50aXR5IG11c3QgYmUgYWJvdmUgemVybxodIXRoaXMubWF0Y2'
    'hlcygnXjArKFxcLjArKT8kJylyHjIcXlswLTldezEsMTV9KFwuWzAtOV17MSw5fSk/JFIIcXVh'
    'bnRpdHkSuwEKCnVuaXRfcHJpY2UYAyABKAsyEC5jb21tb24udjEuTW9uZXlCiQG6SIUBugF/Ci'
    'RpbnZvaWNlX2xpbmUudW5pdF9wcmljZV9ub25fbmVnYXRpdmUSH3VuaXRfcHJpY2UgbXVzdCBu'
    'b3QgYmUgbmVnYXRpdmUaNnRoaXMudW5pdHMgPiAwIHx8ICh0aGlzLnVuaXRzID09IDAgJiYgdG'
    'hpcy5uYW5vcyA+PSAwKcgBAVIJdW5pdFByaWNlEsYBCg9kaXNjb3VudF9hbW91bnQYBCABKAsy'
    'EC5jb21tb24udjEuTW9uZXlCigG6SIYBugGCAQoiaW52b2ljZV9saW5lLmRpc2NvdW50X25vbl'
    '9uZWdhdGl2ZRIkZGlzY291bnRfYW1vdW50IG11c3Qgbm90IGJlIG5lZ2F0aXZlGjZ0aGlzLnVu'
    'aXRzID4gMCB8fCAodGhpcy51bml0cyA9PSAwICYmIHRoaXMubmFub3MgPj0gMClSDmRpc2NvdW'
    '50QW1vdW50EiQKCWl0ZW1fdHlwZRgFIAEoCUIHukgEcgIYMlIIaXRlbVR5cGUSIgoIaXRlbV9y'
    'ZWYYBiABKAlCB7pIBHICGGRSB2l0ZW1SZWYSIgoIdGF4X2NvZGUYByABKAlCB7pIBHICGB5SB3'
    'RheENvZGUSUQoIdGF4X3JhdGUYCCABKAlCNrpIM9gBAXIuMixeKDEwMChcLjB7MSw0fSk/fFsw'
    'LTldezEsMn0oXC5bMC05XXsxLDR9KT8pJFIHdGF4UmF0ZRIjCg10YXhfaW5jbHVzaXZlGAkgAS'
    'gIUgx0YXhJbmNsdXNpdmUSKwoEZGF0YRgKIAEoCzIXLmdvb2dsZS5wcm90b2J1Zi5TdHJ1Y3RS'
    'BGRhdGE=');

@$core.Deprecated('Use createInvoiceRequestDescriptor instead')
const CreateInvoiceRequest$json = {
  '1': 'CreateInvoiceRequest',
  '2': [
    {'1': 'source_type', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'sourceType'},
    {'1': 'source_ref', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'sourceRef'},
    {'1': 'profile_id', '3': 3, '4': 1, '5': 9, '8': {}, '10': 'profileId'},
    {'1': 'contact_id', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'contactId'},
    {'1': 'currency', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'currency'},
    {
      '1': 'lines',
      '3': 6,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.CreateInvoiceLine',
      '8': {},
      '10': 'lines'
    },
    {
      '1': 'payment_terms_days',
      '3': 7,
      '4': 1,
      '5': 5,
      '8': {},
      '10': 'paymentTermsDays'
    },
    {'1': 'issue', '3': 8, '4': 1, '5': 8, '10': 'issue'},
    {'1': 'deliver', '3': 9, '4': 1, '5': 8, '10': 'deliver'},
    {
      '1': 'allow_part_payment',
      '3': 10,
      '4': 1,
      '5': 8,
      '10': 'allowPartPayment'
    },
    {
      '1': 'data',
      '3': 11,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
    {
      '1': 'layaway',
      '3': 12,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayTerms',
      '10': 'layaway'
    },
  ],
};

/// Descriptor for `CreateInvoiceRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createInvoiceRequestDescriptor = $convert.base64Decode(
    'ChRDcmVhdGVJbnZvaWNlUmVxdWVzdBIqCgtzb3VyY2VfdHlwZRgBIAEoCUIJukgGcgQQARgyUg'
    'pzb3VyY2VUeXBlEigKCnNvdXJjZV9yZWYYAiABKAlCCbpIBnIEEAEYZFIJc291cmNlUmVmEiYK'
    'CnByb2ZpbGVfaWQYAyABKAlCB7pIBHICGGRSCXByb2ZpbGVJZBImCgpjb250YWN0X2lkGAQgAS'
    'gJQge6SARyAhhkUgljb250YWN0SWQSJAoIY3VycmVuY3kYBSABKAlCCLpIBXIDmAEDUghjdXJy'
    'ZW5jeRJACgVsaW5lcxgGIAMoCzIdLmJpbGxpbmcudjEuQ3JlYXRlSW52b2ljZUxpbmVCC7pICJ'
    'IBBQgBEPQDUgVsaW5lcxI4ChJwYXltZW50X3Rlcm1zX2RheXMYByABKAVCCrpIBxoFGO0CKABS'
    'EHBheW1lbnRUZXJtc0RheXMSFAoFaXNzdWUYCCABKAhSBWlzc3VlEhgKB2RlbGl2ZXIYCSABKA'
    'hSB2RlbGl2ZXISLAoSYWxsb3dfcGFydF9wYXltZW50GAogASgIUhBhbGxvd1BhcnRQYXltZW50'
    'EisKBGRhdGEYCyABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydWN0UgRkYXRhEjIKB2xheWF3YX'
    'kYDCABKAsyGC5iaWxsaW5nLnYxLkxheWF3YXlUZXJtc1IHbGF5YXdheQ==');

@$core.Deprecated('Use createInvoiceResponseDescriptor instead')
const CreateInvoiceResponse$json = {
  '1': 'CreateInvoiceResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
    {'1': 'created', '3': 2, '4': 1, '5': 8, '10': 'created'},
  ],
};

/// Descriptor for `CreateInvoiceResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createInvoiceResponseDescriptor = $convert.base64Decode(
    'ChVDcmVhdGVJbnZvaWNlUmVzcG9uc2USJwoEZGF0YRgBIAEoCzITLmJpbGxpbmcudjEuSW52b2'
    'ljZVIEZGF0YRIYCgdjcmVhdGVkGAIgASgIUgdjcmVhdGVk');

@$core.Deprecated('Use issueCreditNoteRequestDescriptor instead')
const IssueCreditNoteRequest$json = {
  '1': 'IssueCreditNoteRequest',
  '2': [
    {'1': 'invoice_id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'invoiceId'},
    {
      '1': 'reason',
      '3': 2,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.CreditNoteReason',
      '8': {},
      '10': 'reason'
    },
    {
      '1': 'amount',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'amount'
    },
    {'1': 'description', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'description'},
    {'1': 'receipt_id', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'receiptId'},
    {'1': 'reference', '3': 6, '4': 1, '5': 9, '8': {}, '10': 'reference'},
    {'1': 'deliver', '3': 7, '4': 1, '5': 8, '10': 'deliver'},
    {'1': 'prompt_id', '3': 8, '4': 1, '5': 9, '8': {}, '10': 'promptId'},
    {'1': 'refund_id', '3': 9, '4': 1, '5': 9, '8': {}, '10': 'refundId'},
  ],
  '7': {},
};

/// Descriptor for `IssueCreditNoteRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List issueCreditNoteRequestDescriptor = $convert.base64Decode(
    'ChZJc3N1ZUNyZWRpdE5vdGVSZXF1ZXN0EjoKCmludm9pY2VfaWQYASABKAlCG7pIGHIWEAMYKD'
    'IQWzAtOWEtel8tXXszLDQwfVIJaW52b2ljZUlkEkAKBnJlYXNvbhgCIAEoDjIcLmJpbGxpbmcu'
    'djEuQ3JlZGl0Tm90ZVJlYXNvbkIKukgHggEEEAEgAFIGcmVhc29uEqABCgZhbW91bnQYAyABKA'
    'syEC5jb21tb24udjEuTW9uZXlCdrpIc7oBbQobY3JlZGl0X25vdGUuYW1vdW50X3Bvc2l0aXZl'
    'EhdhbW91bnQgbXVzdCBiZSBwb3NpdGl2ZRo1dGhpcy51bml0cyA+IDAgfHwgKHRoaXMudW5pdH'
    'MgPT0gMCAmJiB0aGlzLm5hbm9zID4gMCnIAQFSBmFtb3VudBIqCgtkZXNjcmlwdGlvbhgEIAEo'
    'CUIIukgFcgMY9ANSC2Rlc2NyaXB0aW9uEiYKCnJlY2VpcHRfaWQYBSABKAlCB7pIBHICGChSCX'
    'JlY2VpcHRJZBInCglyZWZlcmVuY2UYBiABKAlCCbpIBnIEEAEYZFIJcmVmZXJlbmNlEhgKB2Rl'
    'bGl2ZXIYByABKAhSB2RlbGl2ZXISJAoJcHJvbXB0X2lkGAggASgJQge6SARyAhhkUghwcm9tcH'
    'RJZBIkCglyZWZ1bmRfaWQYCSABKAlCB7pIBHICGGRSCHJlZnVuZElkOsYBukjCARq/AQoaY3Jl'
    'ZGl0X25vdGUucmVmdW5kX3BheW1lbnQSQGEgcmVmdW5kIG9yIGNoYXJnZWJhY2sgY3JlZGl0IG'
    '5vdGUgbmVlZHMgcHJvbXB0X2lkIG9yIHJlY2VpcHRfaWQaXyh0aGlzLnJlYXNvbiA9PSAxIHx8'
    'IHRoaXMucmVhc29uID09IDIpID8gKHRoaXMucHJvbXB0X2lkICE9ICcnIHx8IHRoaXMucmVjZW'
    'lwdF9pZCAhPSAnJykgOiB0cnVl');

@$core.Deprecated('Use issueCreditNoteResponseDescriptor instead')
const IssueCreditNoteResponse$json = {
  '1': 'IssueCreditNoteResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CreditNote',
      '10': 'data'
    },
    {
      '1': 'invoice',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'invoice'
    },
  ],
};

/// Descriptor for `IssueCreditNoteResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List issueCreditNoteResponseDescriptor = $convert.base64Decode(
    'ChdJc3N1ZUNyZWRpdE5vdGVSZXNwb25zZRIqCgRkYXRhGAEgASgLMhYuYmlsbGluZy52MS5Dcm'
    'VkaXROb3RlUgRkYXRhEi0KB2ludm9pY2UYAiABKAsyEy5iaWxsaW5nLnYxLkludm9pY2VSB2lu'
    'dm9pY2U=');

@$core.Deprecated('Use refundInvoicePaymentRequestDescriptor instead')
const RefundInvoicePaymentRequest$json = {
  '1': 'RefundInvoicePaymentRequest',
  '2': [
    {'1': 'invoice_id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'invoiceId'},
    {
      '1': 'amount',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'amount'
    },
    {'1': 'reference', '3': 3, '4': 1, '5': 9, '8': {}, '10': 'reference'},
    {'1': 'description', '3': 4, '4': 1, '5': 9, '8': {}, '10': 'description'},
    {'1': 'prompt_id', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'promptId'},
  ],
};

/// Descriptor for `RefundInvoicePaymentRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List refundInvoicePaymentRequestDescriptor = $convert.base64Decode(
    'ChtSZWZ1bmRJbnZvaWNlUGF5bWVudFJlcXVlc3QSOgoKaW52b2ljZV9pZBgBIAEoCUIbukgYch'
    'YQAxgoMhBbMC05YS16Xy1dezMsNDB9UglpbnZvaWNlSWQSmAEKBmFtb3VudBgCIAEoCzIQLmNv'
    'bW1vbi52MS5Nb25leUJuukhrugFoChZyZWZ1bmQuYW1vdW50X3Bvc2l0aXZlEhdhbW91bnQgbX'
    'VzdCBiZSBwb3NpdGl2ZRo1dGhpcy51bml0cyA+IDAgfHwgKHRoaXMudW5pdHMgPT0gMCAmJiB0'
    'aGlzLm5hbm9zID4gMClSBmFtb3VudBInCglyZWZlcmVuY2UYAyABKAlCCbpIBnIEEAEYZFIJcm'
    'VmZXJlbmNlEioKC2Rlc2NyaXB0aW9uGAQgASgJQgi6SAVyAxj0A1ILZGVzY3JpcHRpb24SOwoJ'
    'cHJvbXB0X2lkGAUgASgJQh66SBvYAQFyFhADGCgyEFswLTlhLXpfLV17Myw0MH1SCHByb21wdE'
    'lk');

@$core.Deprecated('Use refundInvoicePaymentResponseDescriptor instead')
const RefundInvoicePaymentResponse$json = {
  '1': 'RefundInvoicePaymentResponse',
  '2': [
    {
      '1': 'refund',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.common.v1.StatusResponse',
      '10': 'refund'
    },
    {
      '1': 'invoice',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'invoice'
    },
    {'1': 'refund_id', '3': 3, '4': 1, '5': 9, '10': 'refundId'},
    {'1': 'prompt_id', '3': 4, '4': 1, '5': 9, '10': 'promptId'},
    {
      '1': 'amount',
      '3': 5,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'refundable',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'refundable'
    },
  ],
};

/// Descriptor for `RefundInvoicePaymentResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List refundInvoicePaymentResponseDescriptor = $convert.base64Decode(
    'ChxSZWZ1bmRJbnZvaWNlUGF5bWVudFJlc3BvbnNlEjEKBnJlZnVuZBgBIAEoCzIZLmNvbW1vbi'
    '52MS5TdGF0dXNSZXNwb25zZVIGcmVmdW5kEi0KB2ludm9pY2UYAiABKAsyEy5iaWxsaW5nLnYx'
    'Lkludm9pY2VSB2ludm9pY2USGwoJcmVmdW5kX2lkGAMgASgJUghyZWZ1bmRJZBIbCglwcm9tcH'
    'RfaWQYBCABKAlSCHByb21wdElkEigKBmFtb3VudBgFIAEoCzIQLmNvbW1vbi52MS5Nb25leVIG'
    'YW1vdW50EjAKCnJlZnVuZGFibGUYBiABKAsyEC5jb21tb24udjEuTW9uZXlSCnJlZnVuZGFibG'
    'U=');

@$core.Deprecated('Use getReceiptRequestDescriptor instead')
const GetReceiptRequest$json = {
  '1': 'GetReceiptRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetReceiptRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getReceiptRequestDescriptor = $convert.base64Decode(
    'ChFHZXRSZWNlaXB0UmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy1dez'
    'MsNDB9UgJpZA==');

@$core.Deprecated('Use getReceiptResponseDescriptor instead')
const GetReceiptResponse$json = {
  '1': 'GetReceiptResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Receipt',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetReceiptResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getReceiptResponseDescriptor = $convert.base64Decode(
    'ChJHZXRSZWNlaXB0UmVzcG9uc2USJwoEZGF0YRgBIAEoCzITLmJpbGxpbmcudjEuUmVjZWlwdF'
    'IEZGF0YQ==');

@$core.Deprecated('Use searchReceiptsResponseDescriptor instead')
const SearchReceiptsResponse$json = {
  '1': 'SearchReceiptsResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Receipt',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchReceiptsResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchReceiptsResponseDescriptor =
    $convert.base64Decode(
        'ChZTZWFyY2hSZWNlaXB0c1Jlc3BvbnNlEicKBGRhdGEYASADKAsyEy5iaWxsaW5nLnYxLlJlY2'
        'VpcHRSBGRhdGE=');

@$core.Deprecated('Use getCreditNoteRequestDescriptor instead')
const GetCreditNoteRequest$json = {
  '1': 'GetCreditNoteRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
  ],
};

/// Descriptor for `GetCreditNoteRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCreditNoteRequestDescriptor = $convert.base64Decode(
    'ChRHZXRDcmVkaXROb3RlUmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZA==');

@$core.Deprecated('Use getCreditNoteResponseDescriptor instead')
const GetCreditNoteResponse$json = {
  '1': 'GetCreditNoteResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CreditNote',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetCreditNoteResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCreditNoteResponseDescriptor = $convert.base64Decode(
    'ChVHZXRDcmVkaXROb3RlUmVzcG9uc2USKgoEZGF0YRgBIAEoCzIWLmJpbGxpbmcudjEuQ3JlZG'
    'l0Tm90ZVIEZGF0YQ==');

@$core.Deprecated('Use searchCreditNotesResponseDescriptor instead')
const SearchCreditNotesResponse$json = {
  '1': 'SearchCreditNotesResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.CreditNote',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchCreditNotesResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchCreditNotesResponseDescriptor =
    $convert.base64Decode(
        'ChlTZWFyY2hDcmVkaXROb3Rlc1Jlc3BvbnNlEioKBGRhdGEYASADKAsyFi5iaWxsaW5nLnYxLk'
        'NyZWRpdE5vdGVSBGRhdGE=');

@$core.Deprecated('Use searchInvoicesResponseDescriptor instead')
const SearchInvoicesResponse$json = {
  '1': 'SearchInvoicesResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchInvoicesResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchInvoicesResponseDescriptor =
    $convert.base64Decode(
        'ChZTZWFyY2hJbnZvaWNlc1Jlc3BvbnNlEicKBGRhdGEYASADKAsyEy5iaWxsaW5nLnYxLkludm'
        '9pY2VSBGRhdGE=');

@$core.Deprecated('Use grantCreditRequestDescriptor instead')
const GrantCreditRequest$json = {
  '1': 'GrantCreditRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'profile_id', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'profileId'},
    {'1': 'name', '3': 3, '4': 1, '5': 9, '8': {}, '10': 'name'},
    {
      '1': 'amount',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {'1': 'currency', '3': 5, '4': 1, '5': 9, '8': {}, '10': 'currency'},
    {
      '1': 'expires_at',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'expiresAt'
    },
    {'1': 'priority', '3': 7, '4': 1, '5': 5, '10': 'priority'},
    {
      '1': 'data',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GrantCreditRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List grantCreditRequestDescriptor = $convert.base64Decode(
    'ChJHcmFudENyZWRpdFJlcXVlc3QSLgoCaWQYASABKAlCHrpIG9gBAXIWEAMYKDIQWzAtOWEtel'
    '8tXXszLDQwfVICaWQSJgoKcHJvZmlsZV9pZBgCIAEoCUIHukgEcgIQAVIJcHJvZmlsZUlkEhsK'
    'BG5hbWUYAyABKAlCB7pIBHICEAFSBG5hbWUSKAoGYW1vdW50GAQgASgLMhAuY29tbW9uLnYxLk'
    '1vbmV5UgZhbW91bnQSIwoIY3VycmVuY3kYBSABKAlCB7pIBHICEANSCGN1cnJlbmN5EjkKCmV4'
    'cGlyZXNfYXQYBiABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUglleHBpcmVzQXQSGg'
    'oIcHJpb3JpdHkYByABKAVSCHByaW9yaXR5EisKBGRhdGEYCCABKAsyFy5nb29nbGUucHJvdG9i'
    'dWYuU3RydWN0UgRkYXRh');

@$core.Deprecated('Use grantCreditResponseDescriptor instead')
const GrantCreditResponse$json = {
  '1': 'GrantCreditResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.CreditGrant',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GrantCreditResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List grantCreditResponseDescriptor = $convert.base64Decode(
    'ChNHcmFudENyZWRpdFJlc3BvbnNlEisKBGRhdGEYASABKAsyFy5iaWxsaW5nLnYxLkNyZWRpdE'
    'dyYW50UgRkYXRh');

@$core.Deprecated('Use getCreditBalanceRequestDescriptor instead')
const GetCreditBalanceRequest$json = {
  '1': 'GetCreditBalanceRequest',
  '2': [
    {'1': 'profile_id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'profileId'},
    {'1': 'currency', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'currency'},
  ],
};

/// Descriptor for `GetCreditBalanceRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCreditBalanceRequestDescriptor =
    $convert.base64Decode(
        'ChdHZXRDcmVkaXRCYWxhbmNlUmVxdWVzdBImCgpwcm9maWxlX2lkGAEgASgJQge6SARyAhABUg'
        'lwcm9maWxlSWQSIwoIY3VycmVuY3kYAiABKAlCB7pIBHICEANSCGN1cnJlbmN5');

@$core.Deprecated('Use getCreditBalanceResponseDescriptor instead')
const GetCreditBalanceResponse$json = {
  '1': 'GetCreditBalanceResponse',
  '2': [
    {
      '1': 'balance',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'balance'
    },
  ],
};

/// Descriptor for `GetCreditBalanceResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getCreditBalanceResponseDescriptor =
    $convert.base64Decode(
        'ChhHZXRDcmVkaXRCYWxhbmNlUmVzcG9uc2USKgoHYmFsYW5jZRgBIAEoCzIQLmNvbW1vbi52MS'
        '5Nb25leVIHYmFsYW5jZQ==');

@$core.Deprecated('Use createDiscountRequestDescriptor instead')
const CreateDiscountRequest$json = {
  '1': 'CreateDiscountRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {'1': 'name', '3': 2, '4': 1, '5': 9, '8': {}, '10': 'name'},
    {
      '1': 'discount_type',
      '3': 3,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.DiscountType',
      '10': 'discountType'
    },
    {'1': 'value', '3': 4, '4': 1, '5': 1, '10': 'value'},
    {'1': 'currency', '3': 5, '4': 1, '5': 9, '10': 'currency'},
    {
      '1': 'applicable_to',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'applicableTo'
    },
    {
      '1': 'start_at',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startAt'
    },
    {
      '1': 'end_at',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'endAt'
    },
    {'1': 'max_applications', '3': 9, '4': 1, '5': 5, '10': 'maxApplications'},
    {
      '1': 'data',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Struct',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateDiscountRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createDiscountRequestDescriptor = $convert.base64Decode(
    'ChVDcmVhdGVEaXNjb3VudFJlcXVlc3QSLgoCaWQYASABKAlCHrpIG9gBAXIWEAMYKDIQWzAtOW'
    'Etel8tXXszLDQwfVICaWQSGwoEbmFtZRgCIAEoCUIHukgEcgIQAVIEbmFtZRI9Cg1kaXNjb3Vu'
    'dF90eXBlGAMgASgOMhguYmlsbGluZy52MS5EaXNjb3VudFR5cGVSDGRpc2NvdW50VHlwZRIUCg'
    'V2YWx1ZRgEIAEoAVIFdmFsdWUSGgoIY3VycmVuY3kYBSABKAlSCGN1cnJlbmN5EjwKDWFwcGxp'
    'Y2FibGVfdG8YBiABKAsyFy5nb29nbGUucHJvdG9idWYuU3RydWN0UgxhcHBsaWNhYmxlVG8SNQ'
    'oIc3RhcnRfYXQYByABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUgdzdGFydEF0EjEK'
    'BmVuZF9hdBgIIAEoCzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSBWVuZEF0EikKEG1heF'
    '9hcHBsaWNhdGlvbnMYCSABKAVSD21heEFwcGxpY2F0aW9ucxIrCgRkYXRhGAogASgLMhcuZ29v'
    'Z2xlLnByb3RvYnVmLlN0cnVjdFIEZGF0YQ==');

@$core.Deprecated('Use createDiscountResponseDescriptor instead')
const CreateDiscountResponse$json = {
  '1': 'CreateDiscountResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Discount',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CreateDiscountResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List createDiscountResponseDescriptor =
    $convert.base64Decode(
        'ChZDcmVhdGVEaXNjb3VudFJlc3BvbnNlEigKBGRhdGEYASABKAsyFC5iaWxsaW5nLnYxLkRpc2'
        'NvdW50UgRkYXRh');

@$core.Deprecated('Use searchDiscountsResponseDescriptor instead')
const SearchDiscountsResponse$json = {
  '1': 'SearchDiscountsResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.Discount',
      '10': 'data'
    },
  ],
};

/// Descriptor for `SearchDiscountsResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List searchDiscountsResponseDescriptor =
    $convert.base64Decode(
        'ChdTZWFyY2hEaXNjb3VudHNSZXNwb25zZRIoCgRkYXRhGAEgAygLMhQuYmlsbGluZy52MS5EaX'
        'Njb3VudFIEZGF0YQ==');

@$core.Deprecated('Use layawayTermsDescriptor instead')
const LayawayTerms$json = {
  '1': 'LayawayTerms',
  '2': [
    {
      '1': 'frequency',
      '3': 1,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.LayawayFrequency',
      '8': {},
      '10': 'frequency'
    },
    {'1': 'instalments', '3': 2, '4': 1, '5': 5, '8': {}, '10': 'instalments'},
    {
      '1': 'deposit',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'deposit'
    },
    {'1': 'flexible', '3': 4, '4': 1, '5': 8, '10': 'flexible'},
    {
      '1': 'deposit_window_hours',
      '3': 5,
      '4': 1,
      '5': 5,
      '8': {},
      '10': 'depositWindowHours'
    },
    {
      '1': 'min_payment',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'minPayment'
    },
  ],
};

/// Descriptor for `LayawayTerms`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List layawayTermsDescriptor = $convert.base64Decode(
    'CgxMYXlhd2F5VGVybXMSRgoJZnJlcXVlbmN5GAEgASgOMhwuYmlsbGluZy52MS5MYXlhd2F5Rn'
    'JlcXVlbmN5Qgq6SAeCAQQQASAAUglmcmVxdWVuY3kSKwoLaW5zdGFsbWVudHMYAiABKAVCCbpI'
    'BhoEGBgoAlILaW5zdGFsbWVudHMSrQEKB2RlcG9zaXQYAyABKAsyEC5jb21tb24udjEuTW9uZX'
    'lCgAG6SH26AXoKImxheWF3YXlfdGVybXMuZGVwb3NpdF9ub25fbmVnYXRpdmUSHGRlcG9zaXQg'
    'bXVzdCBub3QgYmUgbmVnYXRpdmUaNnRoaXMudW5pdHMgPiAwIHx8ICh0aGlzLnVuaXRzID09ID'
    'AgJiYgdGhpcy5uYW5vcyA+PSAwKVIHZGVwb3NpdBIaCghmbGV4aWJsZRgEIAEoCFIIZmxleGli'
    'bGUSPAoUZGVwb3NpdF93aW5kb3dfaG91cnMYBSABKAVCCrpIBxoFGNAFKABSEmRlcG9zaXRXaW'
    '5kb3dIb3VycxK+AQoLbWluX3BheW1lbnQYBiABKAsyEC5jb21tb24udjEuTW9uZXlCigG6SIYB'
    'ugGCAQombGF5YXdheV90ZXJtcy5taW5fcGF5bWVudF9ub25fbmVnYXRpdmUSIG1pbl9wYXltZW'
    '50IG11c3Qgbm90IGJlIG5lZ2F0aXZlGjZ0aGlzLnVuaXRzID4gMCB8fCAodGhpcy51bml0cyA9'
    'PSAwICYmIHRoaXMubmFub3MgPj0gMClSCm1pblBheW1lbnQ=');

@$core.Deprecated('Use layawayEntryDescriptor instead')
const LayawayEntry$json = {
  '1': 'LayawayEntry',
  '2': [
    {'1': 'number', '3': 1, '4': 1, '5': 5, '10': 'number'},
    {
      '1': 'due_at',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'dueAt'
    },
    {
      '1': 'amount',
      '3': 3,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'amount'
    },
    {
      '1': 'cumulative',
      '3': 4,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'cumulative'
    },
    {
      '1': 'status',
      '3': 5,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.LayawayEntryStatus',
      '10': 'status'
    },
  ],
};

/// Descriptor for `LayawayEntry`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List layawayEntryDescriptor = $convert.base64Decode(
    'CgxMYXlhd2F5RW50cnkSFgoGbnVtYmVyGAEgASgFUgZudW1iZXISMQoGZHVlX2F0GAIgASgLMh'
    'ouZ29vZ2xlLnByb3RvYnVmLlRpbWVzdGFtcFIFZHVlQXQSKAoGYW1vdW50GAMgASgLMhAuY29t'
    'bW9uLnYxLk1vbmV5UgZhbW91bnQSMAoKY3VtdWxhdGl2ZRgEIAEoCzIQLmNvbW1vbi52MS5Nb2'
    '5leVIKY3VtdWxhdGl2ZRI2CgZzdGF0dXMYBSABKA4yHi5iaWxsaW5nLnYxLkxheWF3YXlFbnRy'
    'eVN0YXR1c1IGc3RhdHVz');

@$core.Deprecated('Use layawayPlanDescriptor instead')
const LayawayPlan$json = {
  '1': 'LayawayPlan',
  '2': [
    {
      '1': 'terms',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayTerms',
      '10': 'terms'
    },
    {
      '1': 'schedule',
      '3': 2,
      '4': 3,
      '5': 11,
      '6': '.billing.v1.LayawayEntry',
      '10': 'schedule'
    },
    {
      '1': 'status',
      '3': 3,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.LayawayStatus',
      '10': 'status'
    },
    {'1': 'entries_paid', '3': 4, '4': 1, '5': 5, '10': 'entriesPaid'},
    {'1': 'entries', '3': 5, '4': 1, '5': 5, '10': 'entries'},
    {
      '1': 'next_due_at',
      '3': 6,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'nextDueAt'
    },
    {
      '1': 'next_minimum',
      '3': 7,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'nextMinimum'
    },
    {
      '1': 'balance',
      '3': 8,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'balance'
    },
    {
      '1': 'paid',
      '3': 9,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'paid'
    },
    {
      '1': 'grace_ends_at',
      '3': 10,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'graceEndsAt'
    },
    {'1': 'grace_days', '3': 11, '4': 1, '5': 5, '10': 'graceDays'},
    {
      '1': 'fee',
      '3': 12,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'fee'
    },
    {
      '1': 'refund_due',
      '3': 13,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'refundDue'
    },
    {
      '1': 'refunded',
      '3': 14,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'refunded'
    },
    {
      '1': 'started_at',
      '3': 15,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'startedAt'
    },
    {
      '1': 'ended_at',
      '3': 16,
      '4': 1,
      '5': 11,
      '6': '.google.protobuf.Timestamp',
      '10': 'endedAt'
    },
    {'1': 'end_reason', '3': 17, '4': 1, '5': 9, '10': 'endReason'},
    {
      '1': 'ended_by',
      '3': 19,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.LayawayCancelInitiator',
      '10': 'endedBy'
    },
    {
      '1': 'min_payment',
      '3': 18,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '10': 'minPayment'
    },
  ],
};

/// Descriptor for `LayawayPlan`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List layawayPlanDescriptor = $convert.base64Decode(
    'CgtMYXlhd2F5UGxhbhIuCgV0ZXJtcxgBIAEoCzIYLmJpbGxpbmcudjEuTGF5YXdheVRlcm1zUg'
    'V0ZXJtcxI0CghzY2hlZHVsZRgCIAMoCzIYLmJpbGxpbmcudjEuTGF5YXdheUVudHJ5UghzY2hl'
    'ZHVsZRIxCgZzdGF0dXMYAyABKA4yGS5iaWxsaW5nLnYxLkxheWF3YXlTdGF0dXNSBnN0YXR1cx'
    'IhCgxlbnRyaWVzX3BhaWQYBCABKAVSC2VudHJpZXNQYWlkEhgKB2VudHJpZXMYBSABKAVSB2Vu'
    'dHJpZXMSOgoLbmV4dF9kdWVfYXQYBiABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUg'
    'luZXh0RHVlQXQSMwoMbmV4dF9taW5pbXVtGAcgASgLMhAuY29tbW9uLnYxLk1vbmV5UgtuZXh0'
    'TWluaW11bRIqCgdiYWxhbmNlGAggASgLMhAuY29tbW9uLnYxLk1vbmV5UgdiYWxhbmNlEiQKBH'
    'BhaWQYCSABKAsyEC5jb21tb24udjEuTW9uZXlSBHBhaWQSPgoNZ3JhY2VfZW5kc19hdBgKIAEo'
    'CzIaLmdvb2dsZS5wcm90b2J1Zi5UaW1lc3RhbXBSC2dyYWNlRW5kc0F0Eh0KCmdyYWNlX2RheX'
    'MYCyABKAVSCWdyYWNlRGF5cxIiCgNmZWUYDCABKAsyEC5jb21tb24udjEuTW9uZXlSA2ZlZRIv'
    'CgpyZWZ1bmRfZHVlGA0gASgLMhAuY29tbW9uLnYxLk1vbmV5UglyZWZ1bmREdWUSLAoIcmVmdW'
    '5kZWQYDiABKAsyEC5jb21tb24udjEuTW9uZXlSCHJlZnVuZGVkEjkKCnN0YXJ0ZWRfYXQYDyAB'
    'KAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUglzdGFydGVkQXQSNQoIZW5kZWRfYXQYEC'
    'ABKAsyGi5nb29nbGUucHJvdG9idWYuVGltZXN0YW1wUgdlbmRlZEF0Eh0KCmVuZF9yZWFzb24Y'
    'ESABKAlSCWVuZFJlYXNvbhI9CghlbmRlZF9ieRgTIAEoDjIiLmJpbGxpbmcudjEuTGF5YXdheU'
    'NhbmNlbEluaXRpYXRvclIHZW5kZWRCeRIxCgttaW5fcGF5bWVudBgSIAEoCzIQLmNvbW1vbi52'
    'MS5Nb25leVIKbWluUGF5bWVudA==');

@$core.Deprecated('Use layawayPolicyDescriptor instead')
const LayawayPolicy$json = {
  '1': 'LayawayPolicy',
  '2': [
    {
      '1': 'enabled',
      '3': 1,
      '4': 1,
      '5': 8,
      '9': 0,
      '10': 'enabled',
      '17': true
    },
    {
      '1': 'min_deposit_percent',
      '3': 2,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 1,
      '10': 'minDepositPercent',
      '17': true
    },
    {
      '1': 'max_term_days',
      '3': 3,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 2,
      '10': 'maxTermDays',
      '17': true
    },
    {
      '1': 'frequencies',
      '3': 4,
      '4': 3,
      '5': 14,
      '6': '.billing.v1.LayawayFrequency',
      '8': {},
      '10': 'frequencies'
    },
    {
      '1': 'max_instalments',
      '3': 5,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 3,
      '10': 'maxInstalments',
      '17': true
    },
    {
      '1': 'deposit_window_hours',
      '3': 6,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 4,
      '10': 'depositWindowHours',
      '17': true
    },
    {
      '1': 'flexible',
      '3': 7,
      '4': 1,
      '5': 8,
      '9': 5,
      '10': 'flexible',
      '17': true
    },
    {
      '1': 'min_payment_percent',
      '3': 8,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 6,
      '10': 'minPaymentPercent',
      '17': true
    },
    {
      '1': 'grace_days',
      '3': 9,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 7,
      '10': 'graceDays',
      '17': true
    },
    {
      '1': 'reminder_days',
      '3': 10,
      '4': 3,
      '5': 5,
      '8': {},
      '10': 'reminderDays'
    },
    {
      '1': 'cancellation_fee_percent',
      '3': 11,
      '4': 1,
      '5': 5,
      '8': {},
      '9': 8,
      '10': 'cancellationFeePercent',
      '17': true
    },
    {
      '1': 'customer_cancel',
      '3': 12,
      '4': 1,
      '5': 8,
      '9': 9,
      '10': 'customerCancel',
      '17': true
    },
  ],
  '8': [
    {'1': '_enabled'},
    {'1': '_min_deposit_percent'},
    {'1': '_max_term_days'},
    {'1': '_max_instalments'},
    {'1': '_deposit_window_hours'},
    {'1': '_flexible'},
    {'1': '_min_payment_percent'},
    {'1': '_grace_days'},
    {'1': '_cancellation_fee_percent'},
    {'1': '_customer_cancel'},
  ],
  '9': [
    {'1': 13, '2': 14},
  ],
};

/// Descriptor for `LayawayPolicy`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List layawayPolicyDescriptor = $convert.base64Decode(
    'Cg1MYXlhd2F5UG9saWN5Eh0KB2VuYWJsZWQYASABKAhIAFIHZW5hYmxlZIgBARI+ChNtaW5fZG'
    'Vwb3NpdF9wZXJjZW50GAIgASgFQgm6SAYaBBhaKABIAVIRbWluRGVwb3NpdFBlcmNlbnSIAQES'
    'MwoNbWF4X3Rlcm1fZGF5cxgDIAEoBUIKukgHGgUY7QIoB0gCUgttYXhUZXJtRGF5c4gBARJTCg'
    'tmcmVxdWVuY2llcxgEIAMoDjIcLmJpbGxpbmcudjEuTGF5YXdheUZyZXF1ZW5jeUITukgQkgEN'
    'EAMYASIHggEEEAEgAFILZnJlcXVlbmNpZXMSNwoPbWF4X2luc3RhbG1lbnRzGAUgASgFQgm6SA'
    'YaBBgYKAJIA1IObWF4SW5zdGFsbWVudHOIAQESQQoUZGVwb3NpdF93aW5kb3dfaG91cnMYBiAB'
    'KAVCCrpIBxoFGKgBKAFIBFISZGVwb3NpdFdpbmRvd0hvdXJziAEBEh8KCGZsZXhpYmxlGAcgAS'
    'gISAVSCGZsZXhpYmxliAEBEj4KE21pbl9wYXltZW50X3BlcmNlbnQYCCABKAVCCbpIBhoEGGQo'
    'AUgGUhFtaW5QYXltZW50UGVyY2VudIgBARItCgpncmFjZV9kYXlzGAkgASgFQgm6SAYaBBgeKA'
    'BIB1IJZ3JhY2VEYXlziAEBEkAKDXJlbWluZGVyX2RheXMYCiADKAVCG7pIGJIBFRAFGAEiDxoN'
    'GA4o8v//////////AVIMcmVtaW5kZXJEYXlzEkgKGGNhbmNlbGxhdGlvbl9mZWVfcGVyY2VudB'
    'gLIAEoBUIJukgGGgQYMigASAhSFmNhbmNlbGxhdGlvbkZlZVBlcmNlbnSIAQESLAoPY3VzdG9t'
    'ZXJfY2FuY2VsGAwgASgISAlSDmN1c3RvbWVyQ2FuY2VsiAEBQgoKCF9lbmFibGVkQhYKFF9taW'
    '5fZGVwb3NpdF9wZXJjZW50QhAKDl9tYXhfdGVybV9kYXlzQhIKEF9tYXhfaW5zdGFsbWVudHNC'
    'FwoVX2RlcG9zaXRfd2luZG93X2hvdXJzQgsKCV9mbGV4aWJsZUIWChRfbWluX3BheW1lbnRfcG'
    'VyY2VudEINCgtfZ3JhY2VfZGF5c0IbChlfY2FuY2VsbGF0aW9uX2ZlZV9wZXJjZW50QhIKEF9j'
    'dXN0b21lcl9jYW5jZWxKBAgNEA4=');

@$core.Deprecated('Use quoteLayawayRequestDescriptor instead')
const QuoteLayawayRequest$json = {
  '1': 'QuoteLayawayRequest',
  '2': [
    {
      '1': 'total',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.common.v1.Money',
      '8': {},
      '10': 'total'
    },
    {
      '1': 'terms',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayTerms',
      '8': {},
      '10': 'terms'
    },
  ],
};

/// Descriptor for `QuoteLayawayRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List quoteLayawayRequestDescriptor = $convert.base64Decode(
    'ChNRdW90ZUxheWF3YXlSZXF1ZXN0Ep4BCgV0b3RhbBgBIAEoCzIQLmNvbW1vbi52MS5Nb25leU'
    'J2ukhzugFtChxxdW90ZV9sYXlhd2F5LnRvdGFsX3Bvc2l0aXZlEhZ0b3RhbCBtdXN0IGJlIHBv'
    'c2l0aXZlGjV0aGlzLnVuaXRzID4gMCB8fCAodGhpcy51bml0cyA9PSAwICYmIHRoaXMubmFub3'
    'MgPiAwKcgBAVIFdG90YWwSNgoFdGVybXMYAiABKAsyGC5iaWxsaW5nLnYxLkxheWF3YXlUZXJt'
    'c0IGukgDyAEBUgV0ZXJtcw==');

@$core.Deprecated('Use quoteLayawayResponseDescriptor instead')
const QuoteLayawayResponse$json = {
  '1': 'QuoteLayawayResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPlan',
      '10': 'data'
    },
    {
      '1': 'policy',
      '3': 2,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPolicy',
      '10': 'policy'
    },
  ],
};

/// Descriptor for `QuoteLayawayResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List quoteLayawayResponseDescriptor = $convert.base64Decode(
    'ChRRdW90ZUxheWF3YXlSZXNwb25zZRIrCgRkYXRhGAEgASgLMhcuYmlsbGluZy52MS5MYXlhd2'
    'F5UGxhblIEZGF0YRIxCgZwb2xpY3kYAiABKAsyGS5iaWxsaW5nLnYxLkxheWF3YXlQb2xpY3lS'
    'BnBvbGljeQ==');

@$core.Deprecated('Use cancelLayawayRequestDescriptor instead')
const CancelLayawayRequest$json = {
  '1': 'CancelLayawayRequest',
  '2': [
    {'1': 'id', '3': 1, '4': 1, '5': 9, '8': {}, '10': 'id'},
    {
      '1': 'initiator',
      '3': 2,
      '4': 1,
      '5': 14,
      '6': '.billing.v1.LayawayCancelInitiator',
      '8': {},
      '10': 'initiator'
    },
    {'1': 'reason', '3': 3, '4': 1, '5': 9, '8': {}, '10': 'reason'},
  ],
};

/// Descriptor for `CancelLayawayRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List cancelLayawayRequestDescriptor = $convert.base64Decode(
    'ChRDYW5jZWxMYXlhd2F5UmVxdWVzdBIrCgJpZBgBIAEoCUIbukgYchYQAxgoMhBbMC05YS16Xy'
    '1dezMsNDB9UgJpZBJMCglpbml0aWF0b3IYAiABKA4yIi5iaWxsaW5nLnYxLkxheWF3YXlDYW5j'
    'ZWxJbml0aWF0b3JCCrpIB4IBBBgBGAJSCWluaXRpYXRvchIgCgZyZWFzb24YAyABKAlCCLpIBX'
    'IDGPQDUgZyZWFzb24=');

@$core.Deprecated('Use cancelLayawayResponseDescriptor instead')
const CancelLayawayResponse$json = {
  '1': 'CancelLayawayResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.Invoice',
      '10': 'data'
    },
  ],
};

/// Descriptor for `CancelLayawayResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List cancelLayawayResponseDescriptor = $convert.base64Decode(
    'ChVDYW5jZWxMYXlhd2F5UmVzcG9uc2USJwoEZGF0YRgBIAEoCzITLmJpbGxpbmcudjEuSW52b2'
    'ljZVIEZGF0YQ==');

@$core.Deprecated('Use getLayawayPolicyRequestDescriptor instead')
const GetLayawayPolicyRequest$json = {
  '1': 'GetLayawayPolicyRequest',
};

/// Descriptor for `GetLayawayPolicyRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getLayawayPolicyRequestDescriptor =
    $convert.base64Decode('ChdHZXRMYXlhd2F5UG9saWN5UmVxdWVzdA==');

@$core.Deprecated('Use getLayawayPolicyResponseDescriptor instead')
const GetLayawayPolicyResponse$json = {
  '1': 'GetLayawayPolicyResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPolicy',
      '10': 'data'
    },
  ],
};

/// Descriptor for `GetLayawayPolicyResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List getLayawayPolicyResponseDescriptor =
    $convert.base64Decode(
        'ChhHZXRMYXlhd2F5UG9saWN5UmVzcG9uc2USLQoEZGF0YRgBIAEoCzIZLmJpbGxpbmcudjEuTG'
        'F5YXdheVBvbGljeVIEZGF0YQ==');

@$core.Deprecated('Use updateLayawayPolicyRequestDescriptor instead')
const UpdateLayawayPolicyRequest$json = {
  '1': 'UpdateLayawayPolicyRequest',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPolicy',
      '8': {},
      '10': 'data'
    },
  ],
};

/// Descriptor for `UpdateLayawayPolicyRequest`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List updateLayawayPolicyRequestDescriptor =
    $convert.base64Decode(
        'ChpVcGRhdGVMYXlhd2F5UG9saWN5UmVxdWVzdBI1CgRkYXRhGAEgASgLMhkuYmlsbGluZy52MS'
        '5MYXlhd2F5UG9saWN5Qga6SAPIAQFSBGRhdGE=');

@$core.Deprecated('Use updateLayawayPolicyResponseDescriptor instead')
const UpdateLayawayPolicyResponse$json = {
  '1': 'UpdateLayawayPolicyResponse',
  '2': [
    {
      '1': 'data',
      '3': 1,
      '4': 1,
      '5': 11,
      '6': '.billing.v1.LayawayPolicy',
      '10': 'data'
    },
  ],
};

/// Descriptor for `UpdateLayawayPolicyResponse`. Decode as a `google.protobuf.DescriptorProto`.
final $typed_data.Uint8List updateLayawayPolicyResponseDescriptor =
    $convert.base64Decode(
        'ChtVcGRhdGVMYXlhd2F5UG9saWN5UmVzcG9uc2USLQoEZGF0YRgBIAEoCzIZLmJpbGxpbmcudj'
        'EuTGF5YXdheVBvbGljeVIEZGF0YQ==');

const $core.Map<$core.String, $core.dynamic> BillingServiceBase$json = {
  '1': 'BillingService',
  '2': [
    {
      '1': 'CreateCatalogVersion',
      '2': '.billing.v1.CreateCatalogVersionRequest',
      '3': '.billing.v1.CreateCatalogVersionResponse',
      '4': {}
    },
    {
      '1': 'GetCatalogVersion',
      '2': '.billing.v1.GetCatalogVersionRequest',
      '3': '.billing.v1.GetCatalogVersionResponse',
      '4': {'34': 1},
    },
    {
      '1': 'PublishCatalogVersion',
      '2': '.billing.v1.PublishCatalogVersionRequest',
      '3': '.billing.v1.PublishCatalogVersionResponse',
      '4': {}
    },
    {
      '1': 'SearchCatalogVersions',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchCatalogVersionsResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'CreatePlan',
      '2': '.billing.v1.CreatePlanRequest',
      '3': '.billing.v1.CreatePlanResponse',
      '4': {}
    },
    {
      '1': 'CreateComponent',
      '2': '.billing.v1.CreateComponentRequest',
      '3': '.billing.v1.CreateComponentResponse',
      '4': {}
    },
    {
      '1': 'CreateTier',
      '2': '.billing.v1.CreateTierRequest',
      '3': '.billing.v1.CreateTierResponse',
      '4': {}
    },
    {
      '1': 'CreateSubscription',
      '2': '.billing.v1.CreateSubscriptionRequest',
      '3': '.billing.v1.CreateSubscriptionResponse',
      '4': {}
    },
    {
      '1': 'GetSubscription',
      '2': '.billing.v1.GetSubscriptionRequest',
      '3': '.billing.v1.GetSubscriptionResponse',
      '4': {'34': 1},
    },
    {
      '1': 'CancelSubscription',
      '2': '.billing.v1.CancelSubscriptionRequest',
      '3': '.billing.v1.CancelSubscriptionResponse',
      '4': {}
    },
    {
      '1': 'ListSubscriptions',
      '2': '.billing.v1.ListSubscriptionsRequest',
      '3': '.billing.v1.ListSubscriptionsResponse',
      '4': {'34': 1},
    },
    {
      '1': 'IngestUsageEvent',
      '2': '.billing.v1.IngestUsageEventRequest',
      '3': '.billing.v1.IngestUsageEventResponse',
      '4': {}
    },
    {
      '1': 'SearchUsageEvents',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchUsageEventsResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'RunBilling',
      '2': '.billing.v1.RunBillingRequest',
      '3': '.billing.v1.RunBillingResponse',
      '4': {}
    },
    {
      '1': 'GetBillingRun',
      '2': '.billing.v1.GetBillingRunRequest',
      '3': '.billing.v1.GetBillingRunResponse',
      '4': {'34': 1},
    },
    {
      '1': 'GetInvoice',
      '2': '.billing.v1.GetInvoiceRequest',
      '3': '.billing.v1.GetInvoiceResponse',
      '4': {'34': 1},
    },
    {
      '1': 'IssueInvoice',
      '2': '.billing.v1.IssueInvoiceRequest',
      '3': '.billing.v1.IssueInvoiceResponse',
      '4': {}
    },
    {
      '1': 'VoidInvoice',
      '2': '.billing.v1.VoidInvoiceRequest',
      '3': '.billing.v1.VoidInvoiceResponse',
      '4': {}
    },
    {
      '1': 'RecordPayment',
      '2': '.billing.v1.RecordPaymentRequest',
      '3': '.billing.v1.RecordPaymentResponse',
      '4': {}
    },
    {
      '1': 'SearchInvoices',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchInvoicesResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'CreateInvoice',
      '2': '.billing.v1.CreateInvoiceRequest',
      '3': '.billing.v1.CreateInvoiceResponse',
      '4': {'34': 2},
    },
    {
      '1': 'IssueCreditNote',
      '2': '.billing.v1.IssueCreditNoteRequest',
      '3': '.billing.v1.IssueCreditNoteResponse',
      '4': {'34': 2},
    },
    {
      '1': 'RefundInvoicePayment',
      '2': '.billing.v1.RefundInvoicePaymentRequest',
      '3': '.billing.v1.RefundInvoicePaymentResponse',
      '4': {'34': 2},
    },
    {
      '1': 'GetReceipt',
      '2': '.billing.v1.GetReceiptRequest',
      '3': '.billing.v1.GetReceiptResponse',
      '4': {'34': 1},
    },
    {
      '1': 'SearchReceipts',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchReceiptsResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'GetCreditNote',
      '2': '.billing.v1.GetCreditNoteRequest',
      '3': '.billing.v1.GetCreditNoteResponse',
      '4': {'34': 1},
    },
    {
      '1': 'SearchCreditNotes',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchCreditNotesResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'GrantCredit',
      '2': '.billing.v1.GrantCreditRequest',
      '3': '.billing.v1.GrantCreditResponse',
      '4': {}
    },
    {
      '1': 'GetCreditBalance',
      '2': '.billing.v1.GetCreditBalanceRequest',
      '3': '.billing.v1.GetCreditBalanceResponse',
      '4': {'34': 1},
    },
    {
      '1': 'CreateDiscount',
      '2': '.billing.v1.CreateDiscountRequest',
      '3': '.billing.v1.CreateDiscountResponse',
      '4': {}
    },
    {
      '1': 'SearchDiscounts',
      '2': '.common.v1.SearchRequest',
      '3': '.billing.v1.SearchDiscountsResponse',
      '4': {'34': 1},
      '6': true,
    },
    {
      '1': 'QuoteLayaway',
      '2': '.billing.v1.QuoteLayawayRequest',
      '3': '.billing.v1.QuoteLayawayResponse',
      '4': {'34': 1},
    },
    {
      '1': 'CancelLayaway',
      '2': '.billing.v1.CancelLayawayRequest',
      '3': '.billing.v1.CancelLayawayResponse',
      '4': {'34': 2},
    },
    {
      '1': 'GetLayawayPolicy',
      '2': '.billing.v1.GetLayawayPolicyRequest',
      '3': '.billing.v1.GetLayawayPolicyResponse',
      '4': {'34': 1},
    },
    {
      '1': 'UpdateLayawayPolicy',
      '2': '.billing.v1.UpdateLayawayPolicyRequest',
      '3': '.billing.v1.UpdateLayawayPolicyResponse',
      '4': {'34': 2},
    },
  ],
  '3': {},
};

@$core.Deprecated('Use billingServiceDescriptor instead')
const $core.Map<$core.String, $core.Map<$core.String, $core.dynamic>>
    BillingServiceBase$messageJson = {
  '.billing.v1.CreateCatalogVersionRequest': CreateCatalogVersionRequest$json,
  '.google.protobuf.Struct': $1.Struct$json,
  '.google.protobuf.Struct.FieldsEntry': $1.Struct_FieldsEntry$json,
  '.google.protobuf.Value': $1.Value$json,
  '.google.protobuf.ListValue': $1.ListValue$json,
  '.billing.v1.CreateCatalogVersionResponse': CreateCatalogVersionResponse$json,
  '.billing.v1.CatalogVersion': CatalogVersion$json,
  '.google.protobuf.Timestamp': $0.Timestamp$json,
  '.billing.v1.Plan': Plan$json,
  '.billing.v1.Component': Component$json,
  '.common.v1.Money': $2.Money$json,
  '.billing.v1.Tier': Tier$json,
  '.billing.v1.GetCatalogVersionRequest': GetCatalogVersionRequest$json,
  '.billing.v1.GetCatalogVersionResponse': GetCatalogVersionResponse$json,
  '.billing.v1.PublishCatalogVersionRequest': PublishCatalogVersionRequest$json,
  '.billing.v1.PublishCatalogVersionResponse':
      PublishCatalogVersionResponse$json,
  '.common.v1.SearchRequest': $4.SearchRequest$json,
  '.common.v1.PageCursor': $4.PageCursor$json,
  '.billing.v1.SearchCatalogVersionsResponse':
      SearchCatalogVersionsResponse$json,
  '.billing.v1.CreatePlanRequest': CreatePlanRequest$json,
  '.billing.v1.CreatePlanResponse': CreatePlanResponse$json,
  '.billing.v1.CreateComponentRequest': CreateComponentRequest$json,
  '.billing.v1.CreateComponentResponse': CreateComponentResponse$json,
  '.billing.v1.CreateTierRequest': CreateTierRequest$json,
  '.billing.v1.CreateTierResponse': CreateTierResponse$json,
  '.billing.v1.CreateSubscriptionRequest': CreateSubscriptionRequest$json,
  '.billing.v1.CreateSubscriptionResponse': CreateSubscriptionResponse$json,
  '.billing.v1.Subscription': Subscription$json,
  '.billing.v1.GetSubscriptionRequest': GetSubscriptionRequest$json,
  '.billing.v1.GetSubscriptionResponse': GetSubscriptionResponse$json,
  '.billing.v1.CancelSubscriptionRequest': CancelSubscriptionRequest$json,
  '.billing.v1.CancelSubscriptionResponse': CancelSubscriptionResponse$json,
  '.billing.v1.ListSubscriptionsRequest': ListSubscriptionsRequest$json,
  '.billing.v1.ListSubscriptionsResponse': ListSubscriptionsResponse$json,
  '.billing.v1.IngestUsageEventRequest': IngestUsageEventRequest$json,
  '.billing.v1.UsageEvent': UsageEvent$json,
  '.google.type.Interval': $3.Interval$json,
  '.billing.v1.IngestUsageEventResponse': IngestUsageEventResponse$json,
  '.billing.v1.SearchUsageEventsResponse': SearchUsageEventsResponse$json,
  '.billing.v1.RunBillingRequest': RunBillingRequest$json,
  '.billing.v1.RunBillingResponse': RunBillingResponse$json,
  '.billing.v1.BillingRun': BillingRun$json,
  '.billing.v1.GetBillingRunRequest': GetBillingRunRequest$json,
  '.billing.v1.GetBillingRunResponse': GetBillingRunResponse$json,
  '.billing.v1.GetInvoiceRequest': GetInvoiceRequest$json,
  '.billing.v1.GetInvoiceResponse': GetInvoiceResponse$json,
  '.billing.v1.Invoice': Invoice$json,
  '.billing.v1.InvoiceLine': InvoiceLine$json,
  '.billing.v1.Receipt': Receipt$json,
  '.billing.v1.CreditNote': CreditNote$json,
  '.billing.v1.LayawayPlan': LayawayPlan$json,
  '.billing.v1.LayawayTerms': LayawayTerms$json,
  '.billing.v1.LayawayEntry': LayawayEntry$json,
  '.billing.v1.IssueInvoiceRequest': IssueInvoiceRequest$json,
  '.billing.v1.IssueInvoiceResponse': IssueInvoiceResponse$json,
  '.billing.v1.VoidInvoiceRequest': VoidInvoiceRequest$json,
  '.billing.v1.VoidInvoiceResponse': VoidInvoiceResponse$json,
  '.billing.v1.RecordPaymentRequest': RecordPaymentRequest$json,
  '.billing.v1.RecordPaymentResponse': RecordPaymentResponse$json,
  '.billing.v1.SearchInvoicesResponse': SearchInvoicesResponse$json,
  '.billing.v1.CreateInvoiceRequest': CreateInvoiceRequest$json,
  '.billing.v1.CreateInvoiceLine': CreateInvoiceLine$json,
  '.billing.v1.CreateInvoiceResponse': CreateInvoiceResponse$json,
  '.billing.v1.IssueCreditNoteRequest': IssueCreditNoteRequest$json,
  '.billing.v1.IssueCreditNoteResponse': IssueCreditNoteResponse$json,
  '.billing.v1.RefundInvoicePaymentRequest': RefundInvoicePaymentRequest$json,
  '.billing.v1.RefundInvoicePaymentResponse': RefundInvoicePaymentResponse$json,
  '.common.v1.StatusResponse': $4.StatusResponse$json,
  '.billing.v1.GetReceiptRequest': GetReceiptRequest$json,
  '.billing.v1.GetReceiptResponse': GetReceiptResponse$json,
  '.billing.v1.SearchReceiptsResponse': SearchReceiptsResponse$json,
  '.billing.v1.GetCreditNoteRequest': GetCreditNoteRequest$json,
  '.billing.v1.GetCreditNoteResponse': GetCreditNoteResponse$json,
  '.billing.v1.SearchCreditNotesResponse': SearchCreditNotesResponse$json,
  '.billing.v1.GrantCreditRequest': GrantCreditRequest$json,
  '.billing.v1.GrantCreditResponse': GrantCreditResponse$json,
  '.billing.v1.CreditGrant': CreditGrant$json,
  '.billing.v1.GetCreditBalanceRequest': GetCreditBalanceRequest$json,
  '.billing.v1.GetCreditBalanceResponse': GetCreditBalanceResponse$json,
  '.billing.v1.CreateDiscountRequest': CreateDiscountRequest$json,
  '.billing.v1.CreateDiscountResponse': CreateDiscountResponse$json,
  '.billing.v1.Discount': Discount$json,
  '.billing.v1.SearchDiscountsResponse': SearchDiscountsResponse$json,
  '.billing.v1.QuoteLayawayRequest': QuoteLayawayRequest$json,
  '.billing.v1.QuoteLayawayResponse': QuoteLayawayResponse$json,
  '.billing.v1.LayawayPolicy': LayawayPolicy$json,
  '.billing.v1.CancelLayawayRequest': CancelLayawayRequest$json,
  '.billing.v1.CancelLayawayResponse': CancelLayawayResponse$json,
  '.billing.v1.GetLayawayPolicyRequest': GetLayawayPolicyRequest$json,
  '.billing.v1.GetLayawayPolicyResponse': GetLayawayPolicyResponse$json,
  '.billing.v1.UpdateLayawayPolicyRequest': UpdateLayawayPolicyRequest$json,
  '.billing.v1.UpdateLayawayPolicyResponse': UpdateLayawayPolicyResponse$json,
};

/// Descriptor for `BillingService`. Decode as a `google.protobuf.ServiceDescriptorProto`.
final $typed_data.Uint8List billingServiceDescriptor = $convert.base64Decode(
    'Cg5CaWxsaW5nU2VydmljZRLcAgoUQ3JlYXRlQ2F0YWxvZ1ZlcnNpb24SJy5iaWxsaW5nLnYxLk'
    'NyZWF0ZUNhdGFsb2dWZXJzaW9uUmVxdWVzdBooLmJpbGxpbmcudjEuQ3JlYXRlQ2F0YWxvZ1Zl'
    'cnNpb25SZXNwb25zZSLwAbpH2AEKB0NhdGFsb2cSHENyZWF0ZSBhIG5ldyBjYXRhbG9nIHZlcn'
    'Npb24amAFDcmVhdGVzIGEgbmV3IGltbXV0YWJsZSBjYXRhbG9nIHZlcnNpb24gY29udGFpbmlu'
    'ZyBwbGFucywgY29tcG9uZW50cywgYW5kIHByaWNpbmcgdGllcnMuIENhdGFsb2dzIG11c3QgYm'
    'UgcHVibGlzaGVkIGJlZm9yZSB0aGV5IGNhbiBiZSB1c2VkIGZvciBiaWxsaW5nLioUY3JlYXRl'
    'Q2F0YWxvZ1ZlcnNpb26CtRgQCg5jYXRhbG9nX21hbmFnZRKQAgoRR2V0Q2F0YWxvZ1ZlcnNpb2'
    '4SJC5iaWxsaW5nLnYxLkdldENhdGFsb2dWZXJzaW9uUmVxdWVzdBolLmJpbGxpbmcudjEuR2V0'
    'Q2F0YWxvZ1ZlcnNpb25SZXNwb25zZSKtAZACAbpHlAEKB0NhdGFsb2cSFUdldCBhIGNhdGFsb2'
    'cgdmVyc2lvbhpfUmV0cmlldmVzIGEgc3BlY2lmaWMgY2F0YWxvZyB2ZXJzaW9uIGJ5IElELCBp'
    'bmNsdWRpbmcgaXRzIHBsYW5zLCBjb21wb25lbnRzLCBhbmQgcHJpY2luZyB0aWVycy4qEWdldE'
    'NhdGFsb2dWZXJzaW9ugrUYDgoMY2F0YWxvZ192aWV3ErICChVQdWJsaXNoQ2F0YWxvZ1ZlcnNp'
    'b24SKC5iaWxsaW5nLnYxLlB1Ymxpc2hDYXRhbG9nVmVyc2lvblJlcXVlc3QaKS5iaWxsaW5nLn'
    'YxLlB1Ymxpc2hDYXRhbG9nVmVyc2lvblJlc3BvbnNlIsMBukerAQoHQ2F0YWxvZxIZUHVibGlz'
    'aCBhIGNhdGFsb2cgdmVyc2lvbhpuUHVibGlzaGVzIGEgY2F0YWxvZyB2ZXJzaW9uIHdpdGggYW'
    '4gZWZmZWN0aXZlIGRhdGUuIFB1Ymxpc2hlZCBjYXRhbG9ncyBiZWNvbWUgYXZhaWxhYmxlIGZv'
    'ciBuZXcgc3Vic2NyaXB0aW9ucy4qFXB1Ymxpc2hDYXRhbG9nVmVyc2lvboK1GBAKDmNhdGFsb2'
    'dfbWFuYWdlEp4CChVTZWFyY2hDYXRhbG9nVmVyc2lvbnMSGC5jb21tb24udjEuU2VhcmNoUmVx'
    'dWVzdBopLmJpbGxpbmcudjEuU2VhcmNoQ2F0YWxvZ1ZlcnNpb25zUmVzcG9uc2UivQGQAgG6R6'
    'QBCgdDYXRhbG9nEhdTZWFyY2ggY2F0YWxvZyB2ZXJzaW9ucxppU2VhcmNoZXMgZm9yIGNhdGFs'
    'b2cgdmVyc2lvbnMgbWF0Y2hpbmcgc3BlY2lmaWVkIGNyaXRlcmlhLiBSZXR1cm5zIGEgc3RyZW'
    'FtIG9mIG1hdGNoaW5nIGNhdGFsb2cgdmVyc2lvbnMuKhVzZWFyY2hDYXRhbG9nVmVyc2lvbnOC'
    'tRgOCgxjYXRhbG9nX3ZpZXcwARLxAQoKQ3JlYXRlUGxhbhIdLmJpbGxpbmcudjEuQ3JlYXRlUG'
    'xhblJlcXVlc3QaHi5iaWxsaW5nLnYxLkNyZWF0ZVBsYW5SZXNwb25zZSKjAbpHjgEKB0NhdGFs'
    'b2cSEUNyZWF0ZSBhIG5ldyBwbGFuGmRDcmVhdGVzIGEgbmV3IGJpbGxpbmcgcGxhbiB3aXRoaW'
    '4gYSBjYXRhbG9nIHZlcnNpb24uIFBsYW5zIGNvbnRhaW4gYmlsbGFibGUgY29tcG9uZW50cyB3'
    'aXRoIHByaWNpbmcuKgpjcmVhdGVQbGFugrUYDQoLcGxhbl9tYW5hZ2USuQIKD0NyZWF0ZUNvbX'
    'BvbmVudBIiLmJpbGxpbmcudjEuQ3JlYXRlQ29tcG9uZW50UmVxdWVzdBojLmJpbGxpbmcudjEu'
    'Q3JlYXRlQ29tcG9uZW50UmVzcG9uc2Ui3AG6R8IBCgdDYXRhbG9nEhZDcmVhdGUgYSBuZXcgY2'
    '9tcG9uZW50Go0BQ3JlYXRlcyBhIG5ldyBiaWxsYWJsZSBjb21wb25lbnQgd2l0aGluIGEgcGxh'
    'bi4gQ29tcG9uZW50cyBkZWZpbmUgdGhlIHByaWNpbmcgbW9kZWwsIGFnZ3JlZ2F0aW9uIHR5cG'
    'UsIGFuZCBmcmVlIHRpZXIvbWluaW11bSBjaGFyZ2Ugc2V0dGluZ3MuKg9jcmVhdGVDb21wb25l'
    'bnSCtRgSChBjb21wb25lbnRfbWFuYWdlEpECCgpDcmVhdGVUaWVyEh0uYmlsbGluZy52MS5Dcm'
    'VhdGVUaWVyUmVxdWVzdBoeLmJpbGxpbmcudjEuQ3JlYXRlVGllclJlc3BvbnNlIsMBukeuAQoH'
    'Q2F0YWxvZxIZQ3JlYXRlIGEgbmV3IHByaWNpbmcgdGllchp8Q3JlYXRlcyBhIG5ldyBwcmljaW'
    '5nIHRpZXIgd2l0aGluIGEgY29tcG9uZW50LiBUaWVycyBkZWZpbmUgcHJpY2UgYnJhY2tldHMg'
    'Zm9yIHRpZXJlZCwgdm9sdW1lLCBhbmQgc3RhaXJzdGVwIHByaWNpbmcgbW9kZWxzLioKY3JlYX'
    'RlVGllcoK1GA0KC3RpZXJfbWFuYWdlEp4CChJDcmVhdGVTdWJzY3JpcHRpb24SJS5iaWxsaW5n'
    'LnYxLkNyZWF0ZVN1YnNjcmlwdGlvblJlcXVlc3QaJi5iaWxsaW5nLnYxLkNyZWF0ZVN1YnNjcm'
    'lwdGlvblJlc3BvbnNlIrgBukebAQoNU3Vic2NyaXB0aW9ucxIZQ3JlYXRlIGEgbmV3IHN1YnNj'
    'cmlwdGlvbhpbQ3JlYXRlcyBhIG5ldyBzdWJzY3JpcHRpb24gbGlua2luZyBhIGN1c3RvbWVyIH'
    'RvIGEgcGxhbiB3aXRoaW4gYSBwdWJsaXNoZWQgY2F0YWxvZyB2ZXJzaW9uLioSY3JlYXRlU3Vi'
    'c2NyaXB0aW9ugrUYFQoTc3Vic2NyaXB0aW9uX21hbmFnZRL0AQoPR2V0U3Vic2NyaXB0aW9uEi'
    'IuYmlsbGluZy52MS5HZXRTdWJzY3JpcHRpb25SZXF1ZXN0GiMuYmlsbGluZy52MS5HZXRTdWJz'
    'Y3JpcHRpb25SZXNwb25zZSKXAZACAbpHegoNU3Vic2NyaXB0aW9ucxISR2V0IGEgc3Vic2NyaX'
    'B0aW9uGkRSZXRyaWV2ZXMgYSBzcGVjaWZpYyBzdWJzY3JpcHRpb24gYnkgSUQgaW5jbHVkaW5n'
    'IGl0cyBjdXJyZW50IHN0YXRlLioPZ2V0U3Vic2NyaXB0aW9ugrUYEwoRc3Vic2NyaXB0aW9uX3'
    'ZpZXcSpQIKEkNhbmNlbFN1YnNjcmlwdGlvbhIlLmJpbGxpbmcudjEuQ2FuY2VsU3Vic2NyaXB0'
    'aW9uUmVxdWVzdBomLmJpbGxpbmcudjEuQ2FuY2VsU3Vic2NyaXB0aW9uUmVzcG9uc2UivwG6R6'
    'IBCg1TdWJzY3JpcHRpb25zEhVDYW5jZWwgYSBzdWJzY3JpcHRpb24aZkNhbmNlbHMgYW4gYWN0'
    'aXZlIHN1YnNjcmlwdGlvbi4gVGhlIHN1YnNjcmlwdGlvbiByZW1haW5zIGFjdGl2ZSB1bnRpbC'
    'B0aGUgY3VycmVudCBiaWxsaW5nIHBlcmlvZCBlbmRzLioSY2FuY2VsU3Vic2NyaXB0aW9ugrUY'
    'FQoTc3Vic2NyaXB0aW9uX21hbmFnZRLvAQoRTGlzdFN1YnNjcmlwdGlvbnMSJC5iaWxsaW5nLn'
    'YxLkxpc3RTdWJzY3JpcHRpb25zUmVxdWVzdBolLmJpbGxpbmcudjEuTGlzdFN1YnNjcmlwdGlv'
    'bnNSZXNwb25zZSKMAZACAbpHbwoNU3Vic2NyaXB0aW9ucxIbTGlzdCBjdXN0b21lciBzdWJzY3'
    'JpcHRpb25zGi5MaXN0cyBhbGwgYWN0aXZlIHN1YnNjcmlwdGlvbnMgZm9yIGEgY3VzdG9tZXIu'
    'KhFsaXN0U3Vic2NyaXB0aW9uc4K1GBMKEXN1YnNjcmlwdGlvbl92aWV3EpgCChBJbmdlc3RVc2'
    'FnZUV2ZW50EiMuYmlsbGluZy52MS5Jbmdlc3RVc2FnZUV2ZW50UmVxdWVzdBokLmJpbGxpbmcu'
    'djEuSW5nZXN0VXNhZ2VFdmVudFJlc3BvbnNlIrgBukeiAQoFVXNhZ2USFEluZ2VzdCBhIHVzYW'
    'dlIGV2ZW50GnFJbmdlc3RzIHVzYWdlIGV2ZW50cyBmb3IgbWV0ZXJpbmcuIEV2ZW50cyBhcmUg'
    'aWRlbXBvdGVudCBiYXNlZCBvbiBldmVudF9pZCAtIGR1cGxpY2F0ZSBldmVudHMgYXJlIHNhZm'
    'VseSBpZ25vcmVkLioQaW5nZXN0VXNhZ2VFdmVudIK1GA4KDHVzYWdlX2luZ2VzdBKiAgoRU2Vh'
    'cmNoVXNhZ2VFdmVudHMSGC5jb21tb24udjEuU2VhcmNoUmVxdWVzdBolLmJpbGxpbmcudjEuU2'
    'VhcmNoVXNhZ2VFdmVudHNSZXNwb25zZSLJAZACAbpHsgEKBVVzYWdlEhNTZWFyY2ggdXNhZ2Ug'
    'ZXZlbnRzGoABU2VhcmNoZXMgZm9yIHVzYWdlIGV2ZW50cyBtYXRjaGluZyBzcGVjaWZpZWQgY3'
    'JpdGVyaWEuIFN1cHBvcnRzIGZpbHRlcmluZyBieSBzdWJzY3JpcHRpb24sIGN1c3RvbWVyLCBt'
    'ZXRyaWMga2V5LCBhbmQgdGltZSByYW5nZS4qEXNlYXJjaFVzYWdlRXZlbnRzgrUYDAoKdXNhZ2'
    'VfdmlldzABErICCgpSdW5CaWxsaW5nEh0uYmlsbGluZy52MS5SdW5CaWxsaW5nUmVxdWVzdBoe'
    'LmJpbGxpbmcudjEuUnVuQmlsbGluZ1Jlc3BvbnNlIuQBukfIAQoHQmlsbGluZxITRXhlY3V0ZS'
    'BiaWxsaW5nIHJ1bhqbAUV4ZWN1dGVzIHRoZSBmdWxsIGJpbGxpbmcgcGlwZWxpbmUgZm9yIGEg'
    'c3Vic2NyaXB0aW9uOiBtZXRlcmluZywgcmF0aW5nLCBkaXNjb3VudGluZywgY3JlZGl0aW5nLC'
    'BpbnZvaWNpbmcuIElkZW1wb3RlbnQgcGVyIHN1YnNjcmlwdGlvbitwZXJpb2QgY29tYmluYXRp'
    'b24uKgpydW5CaWxsaW5ngrUYFAoSYmlsbGluZ19ydW5fbWFuYWdlEooCCg1HZXRCaWxsaW5nUn'
    'VuEiAuYmlsbGluZy52MS5HZXRCaWxsaW5nUnVuUmVxdWVzdBohLmJpbGxpbmcudjEuR2V0Qmls'
    'bGluZ1J1blJlc3BvbnNlIrMBkAIBukeWAQoHQmlsbGluZxIRR2V0IGEgYmlsbGluZyBydW4aaV'
    'JldHJpZXZlcyBhIGJpbGxpbmcgcnVuIGJ5IElEIGluY2x1ZGluZyBpdHMgY3VycmVudCBzdGF0'
    'ZSwgYXNzb2NpYXRlZCBpbnZvaWNlLCBhbmQgYW55IGVycm9yIGluZm9ybWF0aW9uLioNZ2V0Qm'
    'lsbGluZ1J1boK1GBIKEGJpbGxpbmdfcnVuX3ZpZXcS3wEKCkdldEludm9pY2USHS5iaWxsaW5n'
    'LnYxLkdldEludm9pY2VSZXF1ZXN0Gh4uYmlsbGluZy52MS5HZXRJbnZvaWNlUmVzcG9uc2UikQ'
    'GQAgG6R3kKCEludm9pY2VzEg5HZXQgYW4gaW52b2ljZRpRUmV0cmlldmVzIGFuIGludm9pY2Ug'
    'YnkgSUQgaW5jbHVkaW5nIGFsbCBsaW5lIGl0ZW1zLCBhbW91bnRzLCBhbmQgcGF5bWVudCBzdG'
    'F0dXMuKgpnZXRJbnZvaWNlgrUYDgoMaW52b2ljZV92aWV3EvkBCgxJc3N1ZUludm9pY2USHy5i'
    'aWxsaW5nLnYxLklzc3VlSW52b2ljZVJlcXVlc3QaIC5iaWxsaW5nLnYxLklzc3VlSW52b2ljZV'
    'Jlc3BvbnNlIqUBukeNAQoISW52b2ljZXMSEElzc3VlIGFuIGludm9pY2UaYUlzc3VlcyBhIGRy'
    'YWZ0IGludm9pY2UsIG1ha2luZyBpdCB2aXNpYmxlIHRvIHRoZSBjdXN0b21lci4gSW52b2ljZX'
    'MgYXJlIGltbXV0YWJsZSBhZnRlciBpc3N1YW5jZS4qDGlzc3VlSW52b2ljZYK1GBAKDmludm9p'
    'Y2VfbWFuYWdlEusBCgtWb2lkSW52b2ljZRIeLmJpbGxpbmcudjEuVm9pZEludm9pY2VSZXF1ZX'
    'N0Gh8uYmlsbGluZy52MS5Wb2lkSW52b2ljZVJlc3BvbnNlIpoBukeCAQoISW52b2ljZXMSD1Zv'
    'aWQgYW4gaW52b2ljZRpYVm9pZHMgYW4gaW52b2ljZSwgY2FuY2VsbGluZyBhbnkgb3V0c3Rhbm'
    'RpbmcgY2hhcmdlcy4gQ2Fubm90IHZvaWQgYWxyZWFkeS1wYWlkIGludm9pY2VzLioLdm9pZElu'
    'dm9pY2WCtRgQCg5pbnZvaWNlX21hbmFnZRLJAgoNUmVjb3JkUGF5bWVudBIgLmJpbGxpbmcudj'
    'EuUmVjb3JkUGF5bWVudFJlcXVlc3QaIS5iaWxsaW5nLnYxLlJlY29yZFBheW1lbnRSZXNwb25z'
    'ZSLyAbpH2gEKCEludm9pY2VzEhZSZWNvcmQgaW52b2ljZSBwYXltZW50GqYBUmVjb3JkcyBhIH'
    'BheW1lbnQgYWdhaW5zdCBhbiBpc3N1ZWQgaW52b2ljZSBhbmQgaXNzdWVzIGl0cyByZWNlaXB0'
    'LiBQbGF0Zm9ybSBwYXltZW50cyBhcmUgdmVyaWZpZWQgd2l0aCB0aGUgcGF5bWVudCBzZXJ2aW'
    'NlOyB0aGUgbGVkZ2VyIHBvc3RpbmcgaXMgdGhlIHBheW1lbnQgY29yZSdzLioNcmVjb3JkUGF5'
    'bWVudIK1GBAKDnBheW1lbnRfcmVjb3JkEtwCCg5TZWFyY2hJbnZvaWNlcxIYLmNvbW1vbi52MS'
    '5TZWFyY2hSZXF1ZXN0GiIuYmlsbGluZy52MS5TZWFyY2hJbnZvaWNlc1Jlc3BvbnNlIokCkAIB'
    'ukfwAQoISW52b2ljZXMSD1NlYXJjaCBpbnZvaWNlcxrCAVNlYXJjaGVzIGZvciBpbnZvaWNlcy'
    'BtYXRjaGluZyBzcGVjaWZpZWQgY3JpdGVyaWEuIFN1cHBvcnRzIGZpbHRlcmluZyBieSBjdXN0'
    'b21lciAocHJvZmlsZV9pZCwgY29udGFjdF9pZCksIHN1YnNjcmlwdGlvbiwgcHJvZHVjdCBzb3'
    'VyY2UgKHNvdXJjZV90eXBlLCBzb3VyY2VfcmVmKSwgc3RhdGUsIGRhdGUgcmFuZ2UsIGFuZCBh'
    'bW91bnQuKg5zZWFyY2hJbnZvaWNlc4K1GA4KDGludm9pY2VfdmlldzABEsECCg1DcmVhdGVJbn'
    'ZvaWNlEiAuYmlsbGluZy52MS5DcmVhdGVJbnZvaWNlUmVxdWVzdBohLmJpbGxpbmcudjEuQ3Jl'
    'YXRlSW52b2ljZVJlc3BvbnNlIuoBkAICukfPAQoISW52b2ljZXMSEUNyZWF0ZSBhbiBpbnZvaW'
    'NlGqABQ3JlYXRlcyBhbiBpbnZvaWNlIGZvciBhIHByb2R1Y3QncyBzYWxlIHdpdGggaXRzIGxp'
    'bmVzIGFuZCB0YXgsIG9wdGlvbmFsbHkgaXNzdWluZyBhbmQgZGVsaXZlcmluZyBpdC4gQSByZX'
    'RyeSB3aXRoIHRoZSBzYW1lIHNvdXJjZSByZXR1cm5zIHRoZSBleGlzdGluZyBpbnZvaWNlLioN'
    'Y3JlYXRlSW52b2ljZYK1GBAKDmludm9pY2VfbWFuYWdlEucCCg9Jc3N1ZUNyZWRpdE5vdGUSIi'
    '5iaWxsaW5nLnYxLklzc3VlQ3JlZGl0Tm90ZVJlcXVlc3QaIy5iaWxsaW5nLnYxLklzc3VlQ3Jl'
    'ZGl0Tm90ZVJlc3BvbnNlIooCkAICukfsAQoISW52b2ljZXMSE0lzc3VlIGEgY3JlZGl0IG5vdG'
    'UauQFJc3N1ZXMgYSBudW1iZXJlZCBjcmVkaXQgbm90ZSBhZ2FpbnN0IGFuIGlzc3VlZCBpbnZv'
    'aWNlIGZvciBhIHJlZnVuZCwgY2hhcmdlYmFjaywgYWRqdXN0bWVudCBvciBjYW5jZWxsYXRpb2'
    '4uIFJlZnVuZHMgcmVwb3J0ZWQgYnkgdGhlIHBheW1lbnQgc2VydmljZSBwcm9kdWNlIGNyZWRp'
    'dCBub3RlcyBhdXRvbWF0aWNhbGx5LioPaXNzdWVDcmVkaXROb3RlgrUYEwoRY3JlZGl0X25vdG'
    'VfaXNzdWUSngMKFFJlZnVuZEludm9pY2VQYXltZW50EicuYmlsbGluZy52MS5SZWZ1bmRJbnZv'
    'aWNlUGF5bWVudFJlcXVlc3QaKC5iaWxsaW5nLnYxLlJlZnVuZEludm9pY2VQYXltZW50UmVzcG'
    '9uc2UisgKQAgK6R5cCCghJbnZvaWNlcxIbUmVmdW5kIGFuIGludm9pY2UncyBwYXltZW50GtcB'
    'UmV0dXJucyBwYXJ0IG9yIGFsbCBvZiB0aGUgbW9uZXkgcGFpZCBvbiBhbiBpbnZvaWNlIHRvIH'
    'RoZSBwYXllciB0aHJvdWdoIHRoZSBwcm92aWRlciB0aGF0IGNvbGxlY3RlZCBpdC4gSWRlbXBv'
    'dGVudCBvbiByZWZlcmVuY2UuIFRoZSByZWZ1bmQgY3JlZGl0IG5vdGUgaXMgaXNzdWVkIGF1dG'
    '9tYXRpY2FsbHkgb25jZSB0aGUgcHJvdmlkZXIgY29uZmlybXMgdGhlIHJlZnVuZC4qFHJlZnVu'
    'ZEludm9pY2VQYXltZW50grUYEAoOaW52b2ljZV9yZWZ1bmQS4QEKCkdldFJlY2VpcHQSHS5iaW'
    'xsaW5nLnYxLkdldFJlY2VpcHRSZXF1ZXN0Gh4uYmlsbGluZy52MS5HZXRSZWNlaXB0UmVzcG9u'
    'c2UikwGQAgG6R3sKCEludm9pY2VzEg1HZXQgYSByZWNlaXB0GlRSZXRyaWV2ZXMgYSByZWNlaX'
    'B0OiB0aGUgcGF5bWVudCBpdCByZWNvcmRzLCBpdHMgaW52b2ljZSBhbmQgaXRzIGxlZGdlciB0'
    'cmFuc2FjdGlvbi4qCmdldFJlY2VpcHSCtRgOCgxpbnZvaWNlX3ZpZXcSoQIKDlNlYXJjaFJlY2'
    'VpcHRzEhguY29tbW9uLnYxLlNlYXJjaFJlcXVlc3QaIi5iaWxsaW5nLnYxLlNlYXJjaFJlY2Vp'
    'cHRzUmVzcG9uc2UizgGQAgG6R7UBCghJbnZvaWNlcxIPU2VhcmNoIHJlY2VpcHRzGocBU2Vhcm'
    'NoZXMgZm9yIHJlY2VpcHRzLiBGaWx0ZXJzIChTZWFyY2hSZXF1ZXN0IHByb3BlcnRpZXMpOiBp'
    'bnZvaWNlX2lkLCBwcm9maWxlX2lkLCBjb250YWN0X2lkLCBraW5kOyB0aGUgZGF0ZSByYW5nZS'
    'BhcHBsaWVzIHRvIHBhaWRfYXQuKg5zZWFyY2hSZWNlaXB0c4K1GA4KDGludm9pY2VfdmlldzAB'
    'EtABCg1HZXRDcmVkaXROb3RlEiAuYmlsbGluZy52MS5HZXRDcmVkaXROb3RlUmVxdWVzdBohLm'
    'JpbGxpbmcudjEuR2V0Q3JlZGl0Tm90ZVJlc3BvbnNlInqQAgG6R2IKCEludm9pY2VzEhFHZXQg'
    'YSBjcmVkaXQgbm90ZRo0UmV0cmlldmVzIGEgY3JlZGl0IG5vdGUgd2l0aCB0aGUgaW52b2ljZS'
    'BpdCBjcmVkaXRzLioNZ2V0Q3JlZGl0Tm90ZYK1GA4KDGludm9pY2VfdmlldxK2AgoRU2VhcmNo'
    'Q3JlZGl0Tm90ZXMSGC5jb21tb24udjEuU2VhcmNoUmVxdWVzdBolLmJpbGxpbmcudjEuU2Vhcm'
    'NoQ3JlZGl0Tm90ZXNSZXNwb25zZSLdAZACAbpHxAEKCEludm9pY2VzEhNTZWFyY2ggY3JlZGl0'
    'IG5vdGVzGo8BU2VhcmNoZXMgZm9yIGNyZWRpdCBub3Rlcy4gRmlsdGVycyAoU2VhcmNoUmVxdW'
    'VzdCBwcm9wZXJ0aWVzKTogaW52b2ljZV9pZCwgcHJvZmlsZV9pZCwgY29udGFjdF9pZCwgcmVh'
    'c29uOyB0aGUgZGF0ZSByYW5nZSBhcHBsaWVzIHRvIGlzc3VlZF9hdC4qEXNlYXJjaENyZWRpdE'
    '5vdGVzgrUYDgoMaW52b2ljZV92aWV3MAESnQIKC0dyYW50Q3JlZGl0Eh4uYmlsbGluZy52MS5H'
    'cmFudENyZWRpdFJlcXVlc3QaHy5iaWxsaW5nLnYxLkdyYW50Q3JlZGl0UmVzcG9uc2UizAG6R7'
    'UBCgdDcmVkaXRzEhRHcmFudCBwcmVwYWlkIGNyZWRpdBqGAUNyZWF0ZXMgYSBwcmVwYWlkIGNy'
    'ZWRpdCBncmFudCBmb3IgYSBjdXN0b21lci4gQ3JlZGl0cyBhcmUgYXV0b21hdGljYWxseSBhcH'
    'BsaWVkIGR1cmluZyBiaWxsaW5nIHJ1bnMgYmFzZWQgb24gcHJpb3JpdHkgYW5kIGV4cGlyYXRp'
    'b24uKgtncmFudENyZWRpdIK1GA8KDWNyZWRpdF9tYW5hZ2US/AEKEEdldENyZWRpdEJhbGFuY2'
    'USIy5iaWxsaW5nLnYxLkdldENyZWRpdEJhbGFuY2VSZXF1ZXN0GiQuYmlsbGluZy52MS5HZXRD'
    'cmVkaXRCYWxhbmNlUmVzcG9uc2UinAGQAgG6R4QBCgdDcmVkaXRzEhJHZXQgY3JlZGl0IGJhbG'
    'FuY2UaU1JldHJpZXZlcyB0aGUgdG90YWwgcmVtYWluaW5nIGNyZWRpdCBiYWxhbmNlIGZvciBh'
    'IGN1c3RvbWVyIGluIGEgc3BlY2lmaWMgY3VycmVuY3kuKhBnZXRDcmVkaXRCYWxhbmNlgrUYDQ'
    'oLY3JlZGl0X3ZpZXcSswIKDkNyZWF0ZURpc2NvdW50EiEuYmlsbGluZy52MS5DcmVhdGVEaXNj'
    'b3VudFJlcXVlc3QaIi5iaWxsaW5nLnYxLkNyZWF0ZURpc2NvdW50UmVzcG9uc2Ui2QG6R8ABCg'
    'lEaXNjb3VudHMSEUNyZWF0ZSBhIGRpc2NvdW50Go8BQ3JlYXRlcyBhIG5ldyBkaXNjb3VudCBy'
    'dWxlIHRoYXQgY2FuIGJlIGFwcGxpZWQgZHVyaW5nIGJpbGxpbmcgcnVucy4gU3VwcG9ydHMgcG'
    'VyY2VudGFnZSBhbmQgZml4ZWQgYW1vdW50IGRpc2NvdW50cyB3aXRoIHRpbWUtYm91bmRlZCB2'
    'YWxpZGl0eS4qDmNyZWF0ZURpc2NvdW50grUYEQoPZGlzY291bnRfbWFuYWdlEtYBCg9TZWFyY2'
    'hEaXNjb3VudHMSGC5jb21tb24udjEuU2VhcmNoUmVxdWVzdBojLmJpbGxpbmcudjEuU2VhcmNo'
    'RGlzY291bnRzUmVzcG9uc2UigQGQAgG6R2gKCURpc2NvdW50cxIQU2VhcmNoIGRpc2NvdW50cx'
    'o4U2VhcmNoZXMgZm9yIGRpc2NvdW50IHJ1bGVzIG1hdGNoaW5nIHNwZWNpZmllZCBjcml0ZXJp'
    'YS4qD3NlYXJjaERpc2NvdW50c4K1GA8KDWRpc2NvdW50X3ZpZXcwARKgAgoMUXVvdGVMYXlhd2'
    'F5Eh8uYmlsbGluZy52MS5RdW90ZUxheWF3YXlSZXF1ZXN0GiAuYmlsbGluZy52MS5RdW90ZUxh'
    'eWF3YXlSZXNwb25zZSLMAZACAbpHswEKB0xheWF3YXkSFFF1b3RlIGEgbGF5YXdheSBwbGFuGo'
    'MBQnVpbGRzIHRoZSBwYXltZW50IHNjaGVkdWxlIGEgbGF5YXdheSBzYWxlIG9mIHRoaXMgdG90'
    'YWwgd291bGQgZ2V0IHVuZGVyIHRoZSBwYXJ0aXRpb24ncyBsYXlhd2F5IHBvbGljeSwgd2l0aG'
    '91dCBjcmVhdGluZyBhbnl0aGluZy4qDHF1b3RlTGF5YXdheYK1GA4KDGludm9pY2VfdmlldxKV'
    'AgoNQ2FuY2VsTGF5YXdheRIgLmJpbGxpbmcudjEuQ2FuY2VsTGF5YXdheVJlcXVlc3QaIS5iaW'
    'xsaW5nLnYxLkNhbmNlbExheWF3YXlSZXNwb25zZSK+AZACArpHoAEKB0xheWF3YXkSFUNhbmNl'
    'bCBhIGxheWF3YXkgcGxhbhpvQ2FuY2VscyBhIGxheWF3YXkgcGxhbjogY3JlZGl0cyB0aGUgdW'
    '5wYWlkIHBhcnQgYW5kIGZsYWdzIHdoYXQgd2FzIHBhaWQsIGxlc3MgYW55IGNhbmNlbGxhdGlv'
    'biBmZWUsIGZvciByZWZ1bmQuKg1jYW5jZWxMYXlhd2F5grUYEwoRY3JlZGl0X25vdGVfaXNzdW'
    'UShgIKEEdldExheWF3YXlQb2xpY3kSIy5iaWxsaW5nLnYxLkdldExheWF3YXlQb2xpY3lSZXF1'
    'ZXN0GiQuYmlsbGluZy52MS5HZXRMYXlhd2F5UG9saWN5UmVzcG9uc2UipgGQAgG6R40BCgdMYX'
    'lhd2F5EhZHZXQgdGhlIGxheWF3YXkgcG9saWN5GlhSZXR1cm5zIHRoZSBjYWxsaW5nIHBhcnRp'
    'dGlvbidzIGxheWF3YXkgcG9saWN5LCB3aXRoIHBsYXRmb3JtIGRlZmF1bHRzIGZvciB1bnNldC'
    'B2YWx1ZXMuKhBnZXRMYXlhd2F5UG9saWN5grUYDgoMaW52b2ljZV92aWV3EsACChNVcGRhdGVM'
    'YXlhd2F5UG9saWN5EiYuYmlsbGluZy52MS5VcGRhdGVMYXlhd2F5UG9saWN5UmVxdWVzdBonLm'
    'JpbGxpbmcudjEuVXBkYXRlTGF5YXdheVBvbGljeVJlc3BvbnNlItcBkAICuke1AQoHTGF5YXdh'
    'eRIZVXBkYXRlIHRoZSBsYXlhd2F5IHBvbGljeRp6VHVybnMgbGF5YXdheSBvbiBvciBvZmYgZm'
    '9yIHRoZSBjYWxsaW5nIHBhcnRpdGlvbiBhbmQgc2V0cyBpdHMgbGltaXRzLiBSdW5uaW5nIHBs'
    'YW5zIGtlZXAgdGhlIHRlcm1zIHRoZXkgd2VyZSBpc3N1ZWQgd2l0aC4qE3VwZGF0ZUxheWF3YX'
    'lQb2xpY3mCtRgXChVsYXlhd2F5X3BvbGljeV9tYW5hZ2UaxQ2CtRjADQoPc2VydmljZV9iaWxs'
    'aW5nEgxjYXRhbG9nX3ZpZXcSDmNhdGFsb2dfbWFuYWdlEgtwbGFuX21hbmFnZRIQY29tcG9uZW'
    '50X21hbmFnZRILdGllcl9tYW5hZ2USEXN1YnNjcmlwdGlvbl92aWV3EhNzdWJzY3JpcHRpb25f'
    'bWFuYWdlEgp1c2FnZV92aWV3Egx1c2FnZV9pbmdlc3QSEGJpbGxpbmdfcnVuX3ZpZXcSEmJpbG'
    'xpbmdfcnVuX21hbmFnZRIMaW52b2ljZV92aWV3Eg5pbnZvaWNlX21hbmFnZRIOcGF5bWVudF9y'
    'ZWNvcmQSEWNyZWRpdF9ub3RlX2lzc3VlEg5pbnZvaWNlX3JlZnVuZBILY3JlZGl0X3ZpZXcSDW'
    'NyZWRpdF9tYW5hZ2USDWRpc2NvdW50X3ZpZXcSD2Rpc2NvdW50X21hbmFnZRIPcGF5bWVudF9j'
    'b2xsZWN0Ehpwcm92aWRlcl9zdWJzY3JpcHRpb25fc3luYxIVbGF5YXdheV9wb2xpY3lfbWFuYW'
    'dlGtgCCAESDGNhdGFsb2dfdmlldxIOY2F0YWxvZ19tYW5hZ2USC3BsYW5fbWFuYWdlEhBjb21w'
    'b25lbnRfbWFuYWdlEgt0aWVyX21hbmFnZRIRc3Vic2NyaXB0aW9uX3ZpZXcSE3N1YnNjcmlwdG'
    'lvbl9tYW5hZ2USCnVzYWdlX3ZpZXcSDHVzYWdlX2luZ2VzdBIQYmlsbGluZ19ydW5fdmlldxIS'
    'YmlsbGluZ19ydW5fbWFuYWdlEgxpbnZvaWNlX3ZpZXcSDmludm9pY2VfbWFuYWdlEg5wYXltZW'
    '50X3JlY29yZBIRY3JlZGl0X25vdGVfaXNzdWUSDmludm9pY2VfcmVmdW5kEgtjcmVkaXRfdmll'
    'dxINY3JlZGl0X21hbmFnZRINZGlzY291bnRfdmlldxIPZGlzY291bnRfbWFuYWdlEhVsYXlhd2'
    'F5X3BvbGljeV9tYW5hZ2Ua2AIIAhIMY2F0YWxvZ192aWV3Eg5jYXRhbG9nX21hbmFnZRILcGxh'
    'bl9tYW5hZ2USEGNvbXBvbmVudF9tYW5hZ2USC3RpZXJfbWFuYWdlEhFzdWJzY3JpcHRpb25fdm'
    'lldxITc3Vic2NyaXB0aW9uX21hbmFnZRIKdXNhZ2VfdmlldxIMdXNhZ2VfaW5nZXN0EhBiaWxs'
    'aW5nX3J1bl92aWV3EhJiaWxsaW5nX3J1bl9tYW5hZ2USDGludm9pY2VfdmlldxIOaW52b2ljZV'
    '9tYW5hZ2USDnBheW1lbnRfcmVjb3JkEhFjcmVkaXRfbm90ZV9pc3N1ZRIOaW52b2ljZV9yZWZ1'
    'bmQSC2NyZWRpdF92aWV3Eg1jcmVkaXRfbWFuYWdlEg1kaXNjb3VudF92aWV3Eg9kaXNjb3VudF'
    '9tYW5hZ2USFWxheWF3YXlfcG9saWN5X21hbmFnZRp5CAMSDGNhdGFsb2dfdmlldxIRc3Vic2Ny'
    'aXB0aW9uX3ZpZXcSCnVzYWdlX3ZpZXcSDHVzYWdlX2luZ2VzdBIQYmlsbGluZ19ydW5fdmlldx'
    'IMaW52b2ljZV92aWV3EgtjcmVkaXRfdmlldxINZGlzY291bnRfdmlldxprCAQSDGNhdGFsb2df'
    'dmlldxIRc3Vic2NyaXB0aW9uX3ZpZXcSCnVzYWdlX3ZpZXcSEGJpbGxpbmdfcnVuX3ZpZXcSDG'
    'ludm9pY2VfdmlldxILY3JlZGl0X3ZpZXcSDWRpc2NvdW50X3ZpZXcaMQgFEgxjYXRhbG9nX3Zp'
    'ZXcSEXN1YnNjcmlwdGlvbl92aWV3EgxpbnZvaWNlX3ZpZXca2AIIBhIMY2F0YWxvZ192aWV3Eg'
    '5jYXRhbG9nX21hbmFnZRILcGxhbl9tYW5hZ2USEGNvbXBvbmVudF9tYW5hZ2USC3RpZXJfbWFu'
    'YWdlEhFzdWJzY3JpcHRpb25fdmlldxITc3Vic2NyaXB0aW9uX21hbmFnZRIKdXNhZ2Vfdmlldx'
    'IMdXNhZ2VfaW5nZXN0EhBiaWxsaW5nX3J1bl92aWV3EhJiaWxsaW5nX3J1bl9tYW5hZ2USDGlu'
    'dm9pY2VfdmlldxIOaW52b2ljZV9tYW5hZ2USDnBheW1lbnRfcmVjb3JkEhFjcmVkaXRfbm90ZV'
    '9pc3N1ZRIOaW52b2ljZV9yZWZ1bmQSC2NyZWRpdF92aWV3Eg1jcmVkaXRfbWFuYWdlEg1kaXNj'
    'b3VudF92aWV3Eg9kaXNjb3VudF9tYW5hZ2USFWxheWF3YXlfcG9saWN5X21hbmFnZQ==');
