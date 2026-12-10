// This is a generated file - do not edit.
//
// Generated from checkout/v1/checkout.proto.

// @dart = 3.3

// ignore_for_file: annotate_overrides, camel_case_types, comment_references
// ignore_for_file: constant_identifier_names
// ignore_for_file: curly_braces_in_flow_control_structures
// ignore_for_file: deprecated_member_use_from_same_package, library_prefixes
// ignore_for_file: non_constant_identifier_names, prefer_relative_imports

import 'dart:async' as $async;
import 'dart:core' as $core;

import 'package:protobuf/protobuf.dart' as $pb;

import '../../common/v1/money.pb.dart' as $0;
import 'checkout.pbenum.dart';

export 'package:protobuf/protobuf.dart' show GeneratedMessageGenericExtensions;

export 'checkout.pbenum.dart';

class PayerContact extends $pb.GeneratedMessage {
  factory PayerContact({
    $core.String? contactId,
    $core.String? msisdn,
  }) {
    final result = PayerContact._();
    if (contactId != null) result.contactId = contactId;
    if (msisdn != null) result.msisdn = msisdn;
    return result;
  }

  PayerContact._();

  factory PayerContact.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PayerContact()..mergeFromBuffer(data, registry);
  factory PayerContact.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PayerContact()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'PayerContact',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: PayerContact.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'contactId')
    ..aOS(2, _omitFieldNames ? '' : 'msisdn')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PayerContact clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PayerContact copyWith(void Function(PayerContact) updates) =>
      super.copyWith((message) => updates(message as PayerContact))
          as PayerContact;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use PayerContact() / PayerContact.new instead')
  static PayerContact create() => PayerContact._();
  static $pb.GeneratedMessage $_createMessage() => PayerContact._();
  @$core.override
  PayerContact createEmptyInstance() => PayerContact._();
  @$core.pragma('dart2js:noInline')
  static PayerContact getDefault() =>
      _defaultInstance ??= $pb.GeneratedMessage.$_defaultFor<PayerContact>(
          PayerContact.$_createMessage);
  static PayerContact? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get contactId => $_getSZ(0);
  @$pb.TagNumber(1)
  set contactId($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasContactId() => $_has(0);
  @$pb.TagNumber(1)
  void clearContactId() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get msisdn => $_getSZ(1);
  @$pb.TagNumber(2)
  set msisdn($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasMsisdn() => $_has(1);
  @$pb.TagNumber(2)
  void clearMsisdn() => $_clearField(2);
}

class PayerPrefill extends $pb.GeneratedMessage {
  factory PayerPrefill({
    $core.String? profileId,
    $core.String? displayName,
    $core.String? language,
    $core.Iterable<PayerContact>? contacts,
    $core.String? email,
  }) {
    final result = PayerPrefill._();
    if (profileId != null) result.profileId = profileId;
    if (displayName != null) result.displayName = displayName;
    if (language != null) result.language = language;
    if (contacts != null) result.contacts.addAll(contacts);
    if (email != null) result.email = email;
    return result;
  }

  PayerPrefill._();

  factory PayerPrefill.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PayerPrefill()..mergeFromBuffer(data, registry);
  factory PayerPrefill.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PayerPrefill()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'PayerPrefill',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: PayerPrefill.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'profileId')
    ..aOS(2, _omitFieldNames ? '' : 'displayName')
    ..aOS(3, _omitFieldNames ? '' : 'language')
    ..pPM<PayerContact>(4, _omitFieldNames ? '' : 'contacts',
        subBuilder: PayerContact.$_createMessage)
    ..aOS(5, _omitFieldNames ? '' : 'email')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PayerPrefill clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PayerPrefill copyWith(void Function(PayerPrefill) updates) =>
      super.copyWith((message) => updates(message as PayerPrefill))
          as PayerPrefill;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use PayerPrefill() / PayerPrefill.new instead')
  static PayerPrefill create() => PayerPrefill._();
  static $pb.GeneratedMessage $_createMessage() => PayerPrefill._();
  @$core.override
  PayerPrefill createEmptyInstance() => PayerPrefill._();
  @$core.pragma('dart2js:noInline')
  static PayerPrefill getDefault() =>
      _defaultInstance ??= $pb.GeneratedMessage.$_defaultFor<PayerPrefill>(
          PayerPrefill.$_createMessage);
  static PayerPrefill? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get profileId => $_getSZ(0);
  @$pb.TagNumber(1)
  set profileId($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasProfileId() => $_has(0);
  @$pb.TagNumber(1)
  void clearProfileId() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get displayName => $_getSZ(1);
  @$pb.TagNumber(2)
  set displayName($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasDisplayName() => $_has(1);
  @$pb.TagNumber(2)
  void clearDisplayName() => $_clearField(2);

  @$pb.TagNumber(3)
  $core.String get language => $_getSZ(2);
  @$pb.TagNumber(3)
  set language($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasLanguage() => $_has(2);
  @$pb.TagNumber(3)
  void clearLanguage() => $_clearField(3);

  @$pb.TagNumber(4)
  $pb.PbList<PayerContact> get contacts => $_getList(3);

  /// Email used for card customers when the profile has no EMAIL contact.
  @$pb.TagNumber(5)
  $core.String get email => $_getSZ(4);
  @$pb.TagNumber(5)
  set email($core.String value) => $_setString(4, value);
  @$pb.TagNumber(5)
  $core.bool hasEmail() => $_has(4);
  @$pb.TagNumber(5)
  void clearEmail() => $_clearField(5);
}

/// PaymentMethod is one rail the hosted page can offer.
class PaymentMethod extends $pb.GeneratedMessage {
  factory PaymentMethod({
    $core.String? key,
    $core.String? name,
    $core.String? route,
    $core.String? methodType,
    $core.String? flow,
    $core.Iterable<$core.String>? currencies,
    $core.Iterable<$core.String>? countries,
    $core.bool? wholeAmounts,
    $core.bool? subscriptions,
    $core.bool? requiresProductId,
  }) {
    final result = PaymentMethod._();
    if (key != null) result.key = key;
    if (name != null) result.name = name;
    if (route != null) result.route = route;
    if (methodType != null) result.methodType = methodType;
    if (flow != null) result.flow = flow;
    if (currencies != null) result.currencies.addAll(currencies);
    if (countries != null) result.countries.addAll(countries);
    if (wholeAmounts != null) result.wholeAmounts = wholeAmounts;
    if (subscriptions != null) result.subscriptions = subscriptions;
    if (requiresProductId != null) result.requiresProductId = requiresProductId;
    return result;
  }

  PaymentMethod._();

  factory PaymentMethod.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PaymentMethod()..mergeFromBuffer(data, registry);
  factory PaymentMethod.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PaymentMethod()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'PaymentMethod',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: PaymentMethod.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'key')
    ..aOS(2, _omitFieldNames ? '' : 'name')
    ..aOS(3, _omitFieldNames ? '' : 'route')
    ..aOS(4, _omitFieldNames ? '' : 'methodType')
    ..aOS(5, _omitFieldNames ? '' : 'flow')
    ..pPS(6, _omitFieldNames ? '' : 'currencies')
    ..pPS(7, _omitFieldNames ? '' : 'countries')
    ..aOB(8, _omitFieldNames ? '' : 'wholeAmounts')
    ..aOB(9, _omitFieldNames ? '' : 'subscriptions')
    ..aOB(10, _omitFieldNames ? '' : 'requiresProductId')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PaymentMethod clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PaymentMethod copyWith(void Function(PaymentMethod) updates) =>
      super.copyWith((message) => updates(message as PaymentMethod))
          as PaymentMethod;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use PaymentMethod() / PaymentMethod.new instead')
  static PaymentMethod create() => PaymentMethod._();
  static $pb.GeneratedMessage $_createMessage() => PaymentMethod._();
  @$core.override
  PaymentMethod createEmptyInstance() => PaymentMethod._();
  @$core.pragma('dart2js:noInline')
  static PaymentMethod getDefault() =>
      _defaultInstance ??= $pb.GeneratedMessage.$_defaultFor<PaymentMethod>(
          PaymentMethod.$_createMessage);
  static PaymentMethod? _defaultInstance;

  /// Registry key passed in CreateCheckoutSessionRequest.methods.
  @$pb.TagNumber(1)
  $core.String get key => $_getSZ(0);
  @$pb.TagNumber(1)
  set key($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasKey() => $_has(0);
  @$pb.TagNumber(1)
  void clearKey() => $_clearField(1);

  /// Display name.
  @$pb.TagNumber(2)
  $core.String get name => $_getSZ(1);
  @$pb.TagNumber(2)
  set name($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasName() => $_has(1);
  @$pb.TagNumber(2)
  void clearName() => $_clearField(2);

  /// Payment service route (integration) that collects on this rail.
  @$pb.TagNumber(3)
  $core.String get route => $_getSZ(2);
  @$pb.TagNumber(3)
  set route($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasRoute() => $_has(2);
  @$pb.TagNumber(3)
  void clearRoute() => $_clearField(3);

  /// card | mobile_money | bank_transfer.
  @$pb.TagNumber(4)
  $core.String get methodType => $_getSZ(3);
  @$pb.TagNumber(4)
  set methodType($core.String value) => $_setString(3, value);
  @$pb.TagNumber(4)
  $core.bool hasMethodType() => $_has(3);
  @$pb.TagNumber(4)
  void clearMethodType() => $_clearField(4);

  /// push (prompt on the payer's phone), redirect (provider page) or embed.
  @$pb.TagNumber(5)
  $core.String get flow => $_getSZ(4);
  @$pb.TagNumber(5)
  set flow($core.String value) => $_setString(4, value);
  @$pb.TagNumber(5)
  $core.bool hasFlow() => $_has(4);
  @$pb.TagNumber(5)
  void clearFlow() => $_clearField(5);

  /// ISO 4217 currencies accepted (empty = any).
  @$pb.TagNumber(6)
  $pb.PbList<$core.String> get currencies => $_getList(5);

  /// ISO 3166-1 alpha-2 countries served (empty = any).
  @$pb.TagNumber(7)
  $pb.PbList<$core.String> get countries => $_getList(6);

  /// Only whole currency units can be charged.
  @$pb.TagNumber(8)
  $core.bool get wholeAmounts => $_getBF(7);
  @$pb.TagNumber(8)
  set wholeAmounts($core.bool value) => $_setBool(7, value);
  @$pb.TagNumber(8)
  $core.bool hasWholeAmounts() => $_has(7);
  @$pb.TagNumber(8)
  void clearWholeAmounts() => $_clearField(8);

  /// The provider manages recurring billing itself (Polar).
  @$pb.TagNumber(9)
  $core.bool get subscriptions => $_getBF(8);
  @$pb.TagNumber(9)
  set subscriptions($core.bool value) => $_setBool(8, value);
  @$pb.TagNumber(9)
  $core.bool hasSubscriptions() => $_has(8);
  @$pb.TagNumber(9)
  void clearSubscriptions() => $_clearField(9);

  /// A provider product reference (product_id metadata) is required.
  @$pb.TagNumber(10)
  $core.bool get requiresProductId => $_getBF(9);
  @$pb.TagNumber(10)
  set requiresProductId($core.bool value) => $_setBool(9, value);
  @$pb.TagNumber(10)
  $core.bool hasRequiresProductId() => $_has(9);
  @$pb.TagNumber(10)
  void clearRequiresProductId() => $_clearField(10);
}

class CheckoutSession extends $pb.GeneratedMessage {
  factory CheckoutSession({
    $core.String? ref,
    $core.String? name,
    $core.String? description,
    $0.Money? amount,
    AmountOption? amountOption,
    $core.String? orderRef,
    $core.Iterable<$core.MapEntry<$core.String, $core.String>>? metadata,
    $core.String? returnUrl,
    PayerPrefill? payer,
    SessionStatus? status,
    $core.String? promptId,
    $core.String? pageUrl,
    $core.String? expiresAt,
    $core.String? paymentId,
    $core.String? cancelUrl,
    $core.String? paidMethod,
    $core.String? paidRoute,
    $core.String? paidMethodType,
    $core.String? paidContactId,
    $0.Money? amountMin,
    $0.Money? amountMax,
    InstalmentProgress? progress,
    $core.String? payerContactId,
  }) {
    final result = CheckoutSession._();
    if (ref != null) result.ref = ref;
    if (name != null) result.name = name;
    if (description != null) result.description = description;
    if (amount != null) result.amount = amount;
    if (amountOption != null) result.amountOption = amountOption;
    if (orderRef != null) result.orderRef = orderRef;
    if (metadata != null) result.metadata.addEntries(metadata);
    if (returnUrl != null) result.returnUrl = returnUrl;
    if (payer != null) result.payer = payer;
    if (status != null) result.status = status;
    if (promptId != null) result.promptId = promptId;
    if (pageUrl != null) result.pageUrl = pageUrl;
    if (expiresAt != null) result.expiresAt = expiresAt;
    if (paymentId != null) result.paymentId = paymentId;
    if (cancelUrl != null) result.cancelUrl = cancelUrl;
    if (paidMethod != null) result.paidMethod = paidMethod;
    if (paidRoute != null) result.paidRoute = paidRoute;
    if (paidMethodType != null) result.paidMethodType = paidMethodType;
    if (paidContactId != null) result.paidContactId = paidContactId;
    if (amountMin != null) result.amountMin = amountMin;
    if (amountMax != null) result.amountMax = amountMax;
    if (progress != null) result.progress = progress;
    if (payerContactId != null) result.payerContactId = payerContactId;
    return result;
  }

  CheckoutSession._();

  factory CheckoutSession.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CheckoutSession()..mergeFromBuffer(data, registry);
  factory CheckoutSession.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CheckoutSession()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CheckoutSession',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CheckoutSession.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'ref')
    ..aOS(2, _omitFieldNames ? '' : 'name')
    ..aOS(3, _omitFieldNames ? '' : 'description')
    ..aOM<$0.Money>(4, _omitFieldNames ? '' : 'amount',
        subBuilder: $0.Money.$_createMessage)
    ..aE<AmountOption>(5, _omitFieldNames ? '' : 'amountOption',
        enumValues: AmountOption.values)
    ..aOS(6, _omitFieldNames ? '' : 'orderRef')
    ..m<$core.String, $core.String>(7, _omitFieldNames ? '' : 'metadata',
        entryClassName: 'CheckoutSession.MetadataEntry',
        keyFieldType: $pb.PbFieldType.OS,
        valueFieldType: $pb.PbFieldType.OS,
        packageName: const $pb.PackageName('checkout.v1'))
    ..aOS(8, _omitFieldNames ? '' : 'returnUrl')
    ..aOM<PayerPrefill>(9, _omitFieldNames ? '' : 'payer',
        subBuilder: PayerPrefill.$_createMessage)
    ..aE<SessionStatus>(10, _omitFieldNames ? '' : 'status',
        enumValues: SessionStatus.values)
    ..aOS(11, _omitFieldNames ? '' : 'promptId')
    ..aOS(12, _omitFieldNames ? '' : 'pageUrl')
    ..aOS(13, _omitFieldNames ? '' : 'expiresAt')
    ..aOS(14, _omitFieldNames ? '' : 'paymentId')
    ..aOS(15, _omitFieldNames ? '' : 'cancelUrl')
    ..aOS(16, _omitFieldNames ? '' : 'paidMethod')
    ..aOS(17, _omitFieldNames ? '' : 'paidRoute')
    ..aOS(18, _omitFieldNames ? '' : 'paidMethodType')
    ..aOS(19, _omitFieldNames ? '' : 'paidContactId')
    ..aOM<$0.Money>(20, _omitFieldNames ? '' : 'amountMin',
        subBuilder: $0.Money.$_createMessage)
    ..aOM<$0.Money>(21, _omitFieldNames ? '' : 'amountMax',
        subBuilder: $0.Money.$_createMessage)
    ..aOM<InstalmentProgress>(22, _omitFieldNames ? '' : 'progress',
        subBuilder: InstalmentProgress.$_createMessage)
    ..aOS(23, _omitFieldNames ? '' : 'payerContactId')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CheckoutSession clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CheckoutSession copyWith(void Function(CheckoutSession) updates) =>
      super.copyWith((message) => updates(message as CheckoutSession))
          as CheckoutSession;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use CheckoutSession() / CheckoutSession.new instead')
  static CheckoutSession create() => CheckoutSession._();
  static $pb.GeneratedMessage $_createMessage() => CheckoutSession._();
  @$core.override
  CheckoutSession createEmptyInstance() => CheckoutSession._();
  @$core.pragma('dart2js:noInline')
  static CheckoutSession getDefault() =>
      _defaultInstance ??= $pb.GeneratedMessage.$_defaultFor<CheckoutSession>(
          CheckoutSession.$_createMessage);
  static CheckoutSession? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get ref => $_getSZ(0);
  @$pb.TagNumber(1)
  set ref($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasRef() => $_has(0);
  @$pb.TagNumber(1)
  void clearRef() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get name => $_getSZ(1);
  @$pb.TagNumber(2)
  set name($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasName() => $_has(1);
  @$pb.TagNumber(2)
  void clearName() => $_clearField(2);

  @$pb.TagNumber(3)
  $core.String get description => $_getSZ(2);
  @$pb.TagNumber(3)
  set description($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasDescription() => $_has(2);
  @$pb.TagNumber(3)
  void clearDescription() => $_clearField(3);

  @$pb.TagNumber(4)
  $0.Money get amount => $_getN(3);
  @$pb.TagNumber(4)
  set amount($0.Money value) => $_setField(4, value);
  @$pb.TagNumber(4)
  $core.bool hasAmount() => $_has(3);
  @$pb.TagNumber(4)
  void clearAmount() => $_clearField(4);
  @$pb.TagNumber(4)
  $0.Money ensureAmount() => $_ensure(3);

  @$pb.TagNumber(5)
  AmountOption get amountOption => $_getN(4);
  @$pb.TagNumber(5)
  set amountOption(AmountOption value) => $_setField(5, value);
  @$pb.TagNumber(5)
  $core.bool hasAmountOption() => $_has(4);
  @$pb.TagNumber(5)
  void clearAmountOption() => $_clearField(5);

  @$pb.TagNumber(6)
  $core.String get orderRef => $_getSZ(5);
  @$pb.TagNumber(6)
  set orderRef($core.String value) => $_setString(5, value);
  @$pb.TagNumber(6)
  $core.bool hasOrderRef() => $_has(5);
  @$pb.TagNumber(6)
  void clearOrderRef() => $_clearField(6);

  @$pb.TagNumber(7)
  $pb.PbMap<$core.String, $core.String> get metadata => $_getMap(6);

  @$pb.TagNumber(8)
  $core.String get returnUrl => $_getSZ(7);
  @$pb.TagNumber(8)
  set returnUrl($core.String value) => $_setString(7, value);
  @$pb.TagNumber(8)
  $core.bool hasReturnUrl() => $_has(7);
  @$pb.TagNumber(8)
  void clearReturnUrl() => $_clearField(8);

  @$pb.TagNumber(9)
  PayerPrefill get payer => $_getN(8);
  @$pb.TagNumber(9)
  set payer(PayerPrefill value) => $_setField(9, value);
  @$pb.TagNumber(9)
  $core.bool hasPayer() => $_has(8);
  @$pb.TagNumber(9)
  void clearPayer() => $_clearField(9);
  @$pb.TagNumber(9)
  PayerPrefill ensurePayer() => $_ensure(8);

  @$pb.TagNumber(10)
  SessionStatus get status => $_getN(9);
  @$pb.TagNumber(10)
  set status(SessionStatus value) => $_setField(10, value);
  @$pb.TagNumber(10)
  $core.bool hasStatus() => $_has(9);
  @$pb.TagNumber(10)
  void clearStatus() => $_clearField(10);

  @$pb.TagNumber(11)
  $core.String get promptId => $_getSZ(10);
  @$pb.TagNumber(11)
  set promptId($core.String value) => $_setString(10, value);
  @$pb.TagNumber(11)
  $core.bool hasPromptId() => $_has(10);
  @$pb.TagNumber(11)
  void clearPromptId() => $_clearField(11);

  @$pb.TagNumber(12)
  $core.String get pageUrl => $_getSZ(11);
  @$pb.TagNumber(12)
  set pageUrl($core.String value) => $_setString(11, value);
  @$pb.TagNumber(12)
  $core.bool hasPageUrl() => $_has(11);
  @$pb.TagNumber(12)
  void clearPageUrl() => $_clearField(12);

  @$pb.TagNumber(13)
  $core.String get expiresAt => $_getSZ(12);
  @$pb.TagNumber(13)
  set expiresAt($core.String value) => $_setString(12, value);
  @$pb.TagNumber(13)
  $core.bool hasExpiresAt() => $_has(12);
  @$pb.TagNumber(13)
  void clearExpiresAt() => $_clearField(13);

  @$pb.TagNumber(14)
  $core.String get paymentId => $_getSZ(13);
  @$pb.TagNumber(14)
  set paymentId($core.String value) => $_setString(13, value);
  @$pb.TagNumber(14)
  $core.bool hasPaymentId() => $_has(13);
  @$pb.TagNumber(14)
  void clearPaymentId() => $_clearField(14);

  /// Browser landing when the payer abandons the page (optional).
  @$pb.TagNumber(15)
  $core.String get cancelUrl => $_getSZ(14);
  @$pb.TagNumber(15)
  set cancelUrl($core.String value) => $_setString(14, value);
  @$pb.TagNumber(15)
  $core.bool hasCancelUrl() => $_has(14);
  @$pb.TagNumber(15)
  void clearCancelUrl() => $_clearField(15);

  /// Method key and payment route of the latest payment attempt (empty
  /// before the payer pays). Lets product apps verify a completed session
  /// was paid on the rail they expected.
  @$pb.TagNumber(16)
  $core.String get paidMethod => $_getSZ(15);
  @$pb.TagNumber(16)
  set paidMethod($core.String value) => $_setString(15, value);
  @$pb.TagNumber(16)
  $core.bool hasPaidMethod() => $_has(15);
  @$pb.TagNumber(16)
  void clearPaidMethod() => $_clearField(16);

  @$pb.TagNumber(17)
  $core.String get paidRoute => $_getSZ(16);
  @$pb.TagNumber(17)
  set paidRoute($core.String value) => $_setString(16, value);
  @$pb.TagNumber(17)
  $core.bool hasPaidRoute() => $_has(16);
  @$pb.TagNumber(17)
  void clearPaidRoute() => $_clearField(17);

  /// Portable instrument class of the latest payment attempt (card,
  /// mobile_money, bank_transfer; empty before the payer pays).
  @$pb.TagNumber(18)
  $core.String get paidMethodType => $_getSZ(17);
  @$pb.TagNumber(18)
  set paidMethodType($core.String value) => $_setString(17, value);
  @$pb.TagNumber(18)
  $core.bool hasPaidMethodType() => $_has(17);
  @$pb.TagNumber(18)
  void clearPaidMethodType() => $_clearField(18);

  /// The payer's profile contact (a phone contact id, never the number)
  /// the latest attempt was paid from; empty for card / guest payments.
  /// Billing keeps it to renew a subscription by mobile money.
  @$pb.TagNumber(19)
  $core.String get paidContactId => $_getSZ(18);
  @$pb.TagNumber(19)
  set paidContactId($core.String value) => $_setString(18, value);
  @$pb.TagNumber(19)
  $core.bool hasPaidContactId() => $_has(18);
  @$pb.TagNumber(19)
  void clearPaidContactId() => $_clearField(19);

  /// Bounds a variable session's amount must fall within (layaway
  /// instalments). Unset means unbounded.
  @$pb.TagNumber(20)
  $0.Money get amountMin => $_getN(19);
  @$pb.TagNumber(20)
  set amountMin($0.Money value) => $_setField(20, value);
  @$pb.TagNumber(20)
  $core.bool hasAmountMin() => $_has(19);
  @$pb.TagNumber(20)
  void clearAmountMin() => $_clearField(20);
  @$pb.TagNumber(20)
  $0.Money ensureAmountMin() => $_ensure(19);

  @$pb.TagNumber(21)
  $0.Money get amountMax => $_getN(20);
  @$pb.TagNumber(21)
  set amountMax($0.Money value) => $_setField(21, value);
  @$pb.TagNumber(21)
  $core.bool hasAmountMax() => $_has(20);
  @$pb.TagNumber(21)
  void clearAmountMax() => $_clearField(21);
  @$pb.TagNumber(21)
  $0.Money ensureAmountMax() => $_ensure(20);

  /// Payment plan progress shown above the amount (layaway).
  @$pb.TagNumber(22)
  InstalmentProgress get progress => $_getN(21);
  @$pb.TagNumber(22)
  set progress(InstalmentProgress value) => $_setField(22, value);
  @$pb.TagNumber(22)
  $core.bool hasProgress() => $_has(21);
  @$pb.TagNumber(22)
  void clearProgress() => $_clearField(22);
  @$pb.TagNumber(22)
  InstalmentProgress ensureProgress() => $_ensure(21);

  /// The contact the latest attempt was paid from when it is not one of the
  /// payer's profile contacts (a one-off number the payer typed, or any
  /// number when they have no profile contacts): a contact id, never the
  /// number. Billing sends the receipt to it when the payer has no
  /// profile. Empty for card payments and for numbers on the profile
  /// (paid_contact_id).
  @$pb.TagNumber(23)
  $core.String get payerContactId => $_getSZ(22);
  @$pb.TagNumber(23)
  set payerContactId($core.String value) => $_setString(22, value);
  @$pb.TagNumber(23)
  $core.bool hasPayerContactId() => $_has(22);
  @$pb.TagNumber(23)
  void clearPayerContactId() => $_clearField(23);
}

class CheckoutLink extends $pb.GeneratedMessage {
  factory CheckoutLink({
    $core.String? ref,
    $core.String? name,
    $core.String? description,
    $0.Money? amount,
    AmountOption? amountOption,
    $core.String? orderRef,
    $core.Iterable<$core.MapEntry<$core.String, $core.String>>? metadata,
    $core.String? returnUrl,
    $core.String? pageUrl,
    $core.String? expiresAt,
    $core.bool? active,
    $core.String? cancelUrl,
  }) {
    final result = CheckoutLink._();
    if (ref != null) result.ref = ref;
    if (name != null) result.name = name;
    if (description != null) result.description = description;
    if (amount != null) result.amount = amount;
    if (amountOption != null) result.amountOption = amountOption;
    if (orderRef != null) result.orderRef = orderRef;
    if (metadata != null) result.metadata.addEntries(metadata);
    if (returnUrl != null) result.returnUrl = returnUrl;
    if (pageUrl != null) result.pageUrl = pageUrl;
    if (expiresAt != null) result.expiresAt = expiresAt;
    if (active != null) result.active = active;
    if (cancelUrl != null) result.cancelUrl = cancelUrl;
    return result;
  }

  CheckoutLink._();

  factory CheckoutLink.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CheckoutLink()..mergeFromBuffer(data, registry);
  factory CheckoutLink.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CheckoutLink()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CheckoutLink',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CheckoutLink.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'ref')
    ..aOS(2, _omitFieldNames ? '' : 'name')
    ..aOS(3, _omitFieldNames ? '' : 'description')
    ..aOM<$0.Money>(4, _omitFieldNames ? '' : 'amount',
        subBuilder: $0.Money.$_createMessage)
    ..aE<AmountOption>(5, _omitFieldNames ? '' : 'amountOption',
        enumValues: AmountOption.values)
    ..aOS(6, _omitFieldNames ? '' : 'orderRef')
    ..m<$core.String, $core.String>(7, _omitFieldNames ? '' : 'metadata',
        entryClassName: 'CheckoutLink.MetadataEntry',
        keyFieldType: $pb.PbFieldType.OS,
        valueFieldType: $pb.PbFieldType.OS,
        packageName: const $pb.PackageName('checkout.v1'))
    ..aOS(8, _omitFieldNames ? '' : 'returnUrl')
    ..aOS(9, _omitFieldNames ? '' : 'pageUrl')
    ..aOS(10, _omitFieldNames ? '' : 'expiresAt')
    ..aOB(11, _omitFieldNames ? '' : 'active')
    ..aOS(12, _omitFieldNames ? '' : 'cancelUrl')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CheckoutLink clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CheckoutLink copyWith(void Function(CheckoutLink) updates) =>
      super.copyWith((message) => updates(message as CheckoutLink))
          as CheckoutLink;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use CheckoutLink() / CheckoutLink.new instead')
  static CheckoutLink create() => CheckoutLink._();
  static $pb.GeneratedMessage $_createMessage() => CheckoutLink._();
  @$core.override
  CheckoutLink createEmptyInstance() => CheckoutLink._();
  @$core.pragma('dart2js:noInline')
  static CheckoutLink getDefault() =>
      _defaultInstance ??= $pb.GeneratedMessage.$_defaultFor<CheckoutLink>(
          CheckoutLink.$_createMessage);
  static CheckoutLink? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get ref => $_getSZ(0);
  @$pb.TagNumber(1)
  set ref($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasRef() => $_has(0);
  @$pb.TagNumber(1)
  void clearRef() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get name => $_getSZ(1);
  @$pb.TagNumber(2)
  set name($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasName() => $_has(1);
  @$pb.TagNumber(2)
  void clearName() => $_clearField(2);

  @$pb.TagNumber(3)
  $core.String get description => $_getSZ(2);
  @$pb.TagNumber(3)
  set description($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasDescription() => $_has(2);
  @$pb.TagNumber(3)
  void clearDescription() => $_clearField(3);

  @$pb.TagNumber(4)
  $0.Money get amount => $_getN(3);
  @$pb.TagNumber(4)
  set amount($0.Money value) => $_setField(4, value);
  @$pb.TagNumber(4)
  $core.bool hasAmount() => $_has(3);
  @$pb.TagNumber(4)
  void clearAmount() => $_clearField(4);
  @$pb.TagNumber(4)
  $0.Money ensureAmount() => $_ensure(3);

  @$pb.TagNumber(5)
  AmountOption get amountOption => $_getN(4);
  @$pb.TagNumber(5)
  set amountOption(AmountOption value) => $_setField(5, value);
  @$pb.TagNumber(5)
  $core.bool hasAmountOption() => $_has(4);
  @$pb.TagNumber(5)
  void clearAmountOption() => $_clearField(5);

  @$pb.TagNumber(6)
  $core.String get orderRef => $_getSZ(5);
  @$pb.TagNumber(6)
  set orderRef($core.String value) => $_setString(5, value);
  @$pb.TagNumber(6)
  $core.bool hasOrderRef() => $_has(5);
  @$pb.TagNumber(6)
  void clearOrderRef() => $_clearField(6);

  @$pb.TagNumber(7)
  $pb.PbMap<$core.String, $core.String> get metadata => $_getMap(6);

  @$pb.TagNumber(8)
  $core.String get returnUrl => $_getSZ(7);
  @$pb.TagNumber(8)
  set returnUrl($core.String value) => $_setString(7, value);
  @$pb.TagNumber(8)
  $core.bool hasReturnUrl() => $_has(7);
  @$pb.TagNumber(8)
  void clearReturnUrl() => $_clearField(8);

  @$pb.TagNumber(9)
  $core.String get pageUrl => $_getSZ(8);
  @$pb.TagNumber(9)
  set pageUrl($core.String value) => $_setString(8, value);
  @$pb.TagNumber(9)
  $core.bool hasPageUrl() => $_has(8);
  @$pb.TagNumber(9)
  void clearPageUrl() => $_clearField(9);

  @$pb.TagNumber(10)
  $core.String get expiresAt => $_getSZ(9);
  @$pb.TagNumber(10)
  set expiresAt($core.String value) => $_setString(9, value);
  @$pb.TagNumber(10)
  $core.bool hasExpiresAt() => $_has(9);
  @$pb.TagNumber(10)
  void clearExpiresAt() => $_clearField(10);

  @$pb.TagNumber(11)
  $core.bool get active => $_getBF(10);
  @$pb.TagNumber(11)
  set active($core.bool value) => $_setBool(10, value);
  @$pb.TagNumber(11)
  $core.bool hasActive() => $_has(10);
  @$pb.TagNumber(11)
  void clearActive() => $_clearField(11);

  @$pb.TagNumber(12)
  $core.String get cancelUrl => $_getSZ(11);
  @$pb.TagNumber(12)
  set cancelUrl($core.String value) => $_setString(11, value);
  @$pb.TagNumber(12)
  $core.bool hasCancelUrl() => $_has(11);
  @$pb.TagNumber(12)
  void clearCancelUrl() => $_clearField(12);
}

class CreateCheckoutSessionRequest extends $pb.GeneratedMessage {
  factory CreateCheckoutSessionRequest({
    $core.String? name,
    $core.String? description,
    $0.Money? amount,
    AmountOption? amountOption,
    $core.String? orderRef,
    $core.Iterable<$core.MapEntry<$core.String, $core.String>>? metadata,
    $core.String? returnUrl,
    PayerPrefill? payer,
    $core.Iterable<$core.String>? methods,
    $core.String? cancelUrl,
    $core.Iterable<PaymentAlternative>? alternatives,
    $0.Money? amountMin,
    $0.Money? amountMax,
    InstalmentProgress? progress,
  }) {
    final result = CreateCheckoutSessionRequest._();
    if (name != null) result.name = name;
    if (description != null) result.description = description;
    if (amount != null) result.amount = amount;
    if (amountOption != null) result.amountOption = amountOption;
    if (orderRef != null) result.orderRef = orderRef;
    if (metadata != null) result.metadata.addEntries(metadata);
    if (returnUrl != null) result.returnUrl = returnUrl;
    if (payer != null) result.payer = payer;
    if (methods != null) result.methods.addAll(methods);
    if (cancelUrl != null) result.cancelUrl = cancelUrl;
    if (alternatives != null) result.alternatives.addAll(alternatives);
    if (amountMin != null) result.amountMin = amountMin;
    if (amountMax != null) result.amountMax = amountMax;
    if (progress != null) result.progress = progress;
    return result;
  }

  CreateCheckoutSessionRequest._();

  factory CreateCheckoutSessionRequest.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutSessionRequest()..mergeFromBuffer(data, registry);
  factory CreateCheckoutSessionRequest.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutSessionRequest()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CreateCheckoutSessionRequest',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CreateCheckoutSessionRequest.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'name')
    ..aOS(2, _omitFieldNames ? '' : 'description')
    ..aOM<$0.Money>(3, _omitFieldNames ? '' : 'amount',
        subBuilder: $0.Money.$_createMessage)
    ..aE<AmountOption>(4, _omitFieldNames ? '' : 'amountOption',
        enumValues: AmountOption.values)
    ..aOS(5, _omitFieldNames ? '' : 'orderRef')
    ..m<$core.String, $core.String>(6, _omitFieldNames ? '' : 'metadata',
        entryClassName: 'CreateCheckoutSessionRequest.MetadataEntry',
        keyFieldType: $pb.PbFieldType.OS,
        valueFieldType: $pb.PbFieldType.OS,
        packageName: const $pb.PackageName('checkout.v1'))
    ..aOS(7, _omitFieldNames ? '' : 'returnUrl')
    ..aOM<PayerPrefill>(8, _omitFieldNames ? '' : 'payer',
        subBuilder: PayerPrefill.$_createMessage)
    ..pPS(9, _omitFieldNames ? '' : 'methods')
    ..aOS(10, _omitFieldNames ? '' : 'cancelUrl')
    ..pPM<PaymentAlternative>(11, _omitFieldNames ? '' : 'alternatives',
        subBuilder: PaymentAlternative.$_createMessage)
    ..aOM<$0.Money>(12, _omitFieldNames ? '' : 'amountMin',
        subBuilder: $0.Money.$_createMessage)
    ..aOM<$0.Money>(13, _omitFieldNames ? '' : 'amountMax',
        subBuilder: $0.Money.$_createMessage)
    ..aOM<InstalmentProgress>(14, _omitFieldNames ? '' : 'progress',
        subBuilder: InstalmentProgress.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutSessionRequest clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutSessionRequest copyWith(
          void Function(CreateCheckoutSessionRequest) updates) =>
      super.copyWith(
              (message) => updates(message as CreateCheckoutSessionRequest))
          as CreateCheckoutSessionRequest;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CreateCheckoutSessionRequest() / CreateCheckoutSessionRequest.new instead')
  static CreateCheckoutSessionRequest create() =>
      CreateCheckoutSessionRequest._();
  static $pb.GeneratedMessage $_createMessage() =>
      CreateCheckoutSessionRequest._();
  @$core.override
  CreateCheckoutSessionRequest createEmptyInstance() =>
      CreateCheckoutSessionRequest._();
  @$core.pragma('dart2js:noInline')
  static CreateCheckoutSessionRequest getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CreateCheckoutSessionRequest>(
          CreateCheckoutSessionRequest.$_createMessage);
  static CreateCheckoutSessionRequest? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get name => $_getSZ(0);
  @$pb.TagNumber(1)
  set name($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasName() => $_has(0);
  @$pb.TagNumber(1)
  void clearName() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get description => $_getSZ(1);
  @$pb.TagNumber(2)
  set description($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasDescription() => $_has(1);
  @$pb.TagNumber(2)
  void clearDescription() => $_clearField(2);

  @$pb.TagNumber(3)
  $0.Money get amount => $_getN(2);
  @$pb.TagNumber(3)
  set amount($0.Money value) => $_setField(3, value);
  @$pb.TagNumber(3)
  $core.bool hasAmount() => $_has(2);
  @$pb.TagNumber(3)
  void clearAmount() => $_clearField(3);
  @$pb.TagNumber(3)
  $0.Money ensureAmount() => $_ensure(2);

  @$pb.TagNumber(4)
  AmountOption get amountOption => $_getN(3);
  @$pb.TagNumber(4)
  set amountOption(AmountOption value) => $_setField(4, value);
  @$pb.TagNumber(4)
  $core.bool hasAmountOption() => $_has(3);
  @$pb.TagNumber(4)
  void clearAmountOption() => $_clearField(4);

  @$pb.TagNumber(5)
  $core.String get orderRef => $_getSZ(4);
  @$pb.TagNumber(5)
  set orderRef($core.String value) => $_setString(4, value);
  @$pb.TagNumber(5)
  $core.bool hasOrderRef() => $_has(4);
  @$pb.TagNumber(5)
  void clearOrderRef() => $_clearField(5);

  @$pb.TagNumber(6)
  $pb.PbMap<$core.String, $core.String> get metadata => $_getMap(5);

  @$pb.TagNumber(7)
  $core.String get returnUrl => $_getSZ(6);
  @$pb.TagNumber(7)
  set returnUrl($core.String value) => $_setString(6, value);
  @$pb.TagNumber(7)
  $core.bool hasReturnUrl() => $_has(6);
  @$pb.TagNumber(7)
  void clearReturnUrl() => $_clearField(7);

  @$pb.TagNumber(8)
  PayerPrefill get payer => $_getN(7);
  @$pb.TagNumber(8)
  set payer(PayerPrefill value) => $_setField(8, value);
  @$pb.TagNumber(8)
  $core.bool hasPayer() => $_has(7);
  @$pb.TagNumber(8)
  void clearPayer() => $_clearField(8);
  @$pb.TagNumber(8)
  PayerPrefill ensurePayer() => $_ensure(7);

  @$pb.TagNumber(9)
  $pb.PbList<$core.String> get methods => $_getList(8);

  /// Optional browser landing when the payer abandons the page.
  @$pb.TagNumber(10)
  $core.String get cancelUrl => $_getSZ(9);
  @$pb.TagNumber(10)
  set cancelUrl($core.String value) => $_setString(9, value);
  @$pb.TagNumber(10)
  $core.bool hasCancelUrl() => $_has(9);
  @$pb.TagNumber(10)
  void clearCancelUrl() => $_clearField(10);

  /// Other ways the product can take this payment when the session's own
  /// methods cannot (e.g. card in USD for a KES session): the page offers
  /// each one whose instrument class the session cannot take as a link.
  @$pb.TagNumber(11)
  $pb.PbList<PaymentAlternative> get alternatives => $_getList(10);

  /// Variable sessions only: the smallest and largest amount the payer may
  /// enter (e.g. the next layaway instalment and the balance). Checked on
  /// pay; amount, when set, is the suggested amount.
  @$pb.TagNumber(12)
  $0.Money get amountMin => $_getN(11);
  @$pb.TagNumber(12)
  set amountMin($0.Money value) => $_setField(12, value);
  @$pb.TagNumber(12)
  $core.bool hasAmountMin() => $_has(11);
  @$pb.TagNumber(12)
  void clearAmountMin() => $_clearField(12);
  @$pb.TagNumber(12)
  $0.Money ensureAmountMin() => $_ensure(11);

  @$pb.TagNumber(13)
  $0.Money get amountMax => $_getN(12);
  @$pb.TagNumber(13)
  set amountMax($0.Money value) => $_setField(13, value);
  @$pb.TagNumber(13)
  $core.bool hasAmountMax() => $_has(12);
  @$pb.TagNumber(13)
  void clearAmountMax() => $_clearField(13);
  @$pb.TagNumber(13)
  $0.Money ensureAmountMax() => $_ensure(12);

  /// Payment plan progress to show the payer (layaway).
  @$pb.TagNumber(14)
  InstalmentProgress get progress => $_getN(13);
  @$pb.TagNumber(14)
  set progress(InstalmentProgress value) => $_setField(14, value);
  @$pb.TagNumber(14)
  $core.bool hasProgress() => $_has(13);
  @$pb.TagNumber(14)
  void clearProgress() => $_clearField(14);
  @$pb.TagNumber(14)
  InstalmentProgress ensureProgress() => $_ensure(13);
}

/// InstalmentProgress is a payment plan's progress, shown on the page so
/// the payer sees which instalment they are paying and what is left.
class InstalmentProgress extends $pb.GeneratedMessage {
  factory InstalmentProgress({
    $core.String? label,
    $core.int? entry,
    $core.int? entries,
    $0.Money? paid,
    $0.Money? total,
    $core.String? nextDueAt,
    $core.String? graceEndsAt,
    $core.Iterable<InstalmentProgressEntry>? schedule,
  }) {
    final result = InstalmentProgress._();
    if (label != null) result.label = label;
    if (entry != null) result.entry = entry;
    if (entries != null) result.entries = entries;
    if (paid != null) result.paid = paid;
    if (total != null) result.total = total;
    if (nextDueAt != null) result.nextDueAt = nextDueAt;
    if (graceEndsAt != null) result.graceEndsAt = graceEndsAt;
    if (schedule != null) result.schedule.addAll(schedule);
    return result;
  }

  InstalmentProgress._();

  factory InstalmentProgress.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      InstalmentProgress()..mergeFromBuffer(data, registry);
  factory InstalmentProgress.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      InstalmentProgress()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'InstalmentProgress',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: InstalmentProgress.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'label')
    ..aI(2, _omitFieldNames ? '' : 'entry')
    ..aI(3, _omitFieldNames ? '' : 'entries')
    ..aOM<$0.Money>(4, _omitFieldNames ? '' : 'paid',
        subBuilder: $0.Money.$_createMessage)
    ..aOM<$0.Money>(5, _omitFieldNames ? '' : 'total',
        subBuilder: $0.Money.$_createMessage)
    ..aOS(6, _omitFieldNames ? '' : 'nextDueAt')
    ..aOS(7, _omitFieldNames ? '' : 'graceEndsAt')
    ..pPM<InstalmentProgressEntry>(8, _omitFieldNames ? '' : 'schedule',
        subBuilder: InstalmentProgressEntry.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  InstalmentProgress clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  InstalmentProgress copyWith(void Function(InstalmentProgress) updates) =>
      super.copyWith((message) => updates(message as InstalmentProgress))
          as InstalmentProgress;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use InstalmentProgress() / InstalmentProgress.new instead')
  static InstalmentProgress create() => InstalmentProgress._();
  static $pb.GeneratedMessage $_createMessage() => InstalmentProgress._();
  @$core.override
  InstalmentProgress createEmptyInstance() => InstalmentProgress._();
  @$core.pragma('dart2js:noInline')
  static InstalmentProgress getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<InstalmentProgress>(
          InstalmentProgress.$_createMessage);
  static InstalmentProgress? _defaultInstance;

  /// Short label, e.g. "Layaway".
  @$pb.TagNumber(1)
  $core.String get label => $_getSZ(0);
  @$pb.TagNumber(1)
  set label($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasLabel() => $_has(0);
  @$pb.TagNumber(1)
  void clearLabel() => $_clearField(1);

  /// The scheduled payment this one covers and how many there are.
  @$pb.TagNumber(2)
  $core.int get entry => $_getIZ(1);
  @$pb.TagNumber(2)
  set entry($core.int value) => $_setSignedInt32(1, value);
  @$pb.TagNumber(2)
  $core.bool hasEntry() => $_has(1);
  @$pb.TagNumber(2)
  void clearEntry() => $_clearField(2);

  @$pb.TagNumber(3)
  $core.int get entries => $_getIZ(2);
  @$pb.TagNumber(3)
  set entries($core.int value) => $_setSignedInt32(2, value);
  @$pb.TagNumber(3)
  $core.bool hasEntries() => $_has(2);
  @$pb.TagNumber(3)
  void clearEntries() => $_clearField(3);

  @$pb.TagNumber(4)
  $0.Money get paid => $_getN(3);
  @$pb.TagNumber(4)
  set paid($0.Money value) => $_setField(4, value);
  @$pb.TagNumber(4)
  $core.bool hasPaid() => $_has(3);
  @$pb.TagNumber(4)
  void clearPaid() => $_clearField(4);
  @$pb.TagNumber(4)
  $0.Money ensurePaid() => $_ensure(3);

  @$pb.TagNumber(5)
  $0.Money get total => $_getN(4);
  @$pb.TagNumber(5)
  set total($0.Money value) => $_setField(5, value);
  @$pb.TagNumber(5)
  $core.bool hasTotal() => $_has(4);
  @$pb.TagNumber(5)
  void clearTotal() => $_clearField(5);
  @$pb.TagNumber(5)
  $0.Money ensureTotal() => $_ensure(4);

  /// RFC3339; the next due date (empty when nothing more is scheduled).
  @$pb.TagNumber(6)
  $core.String get nextDueAt => $_getSZ(5);
  @$pb.TagNumber(6)
  set nextDueAt($core.String value) => $_setString(5, value);
  @$pb.TagNumber(6)
  $core.bool hasNextDueAt() => $_has(5);
  @$pb.TagNumber(6)
  void clearNextDueAt() => $_clearField(6);

  /// RFC3339; set while an instalment is overdue: pay by then to keep the plan.
  @$pb.TagNumber(7)
  $core.String get graceEndsAt => $_getSZ(6);
  @$pb.TagNumber(7)
  set graceEndsAt($core.String value) => $_setString(6, value);
  @$pb.TagNumber(7)
  $core.bool hasGraceEndsAt() => $_has(6);
  @$pb.TagNumber(7)
  void clearGraceEndsAt() => $_clearField(7);

  @$pb.TagNumber(8)
  $pb.PbList<InstalmentProgressEntry> get schedule => $_getList(7);
}

/// InstalmentProgressEntry is one scheduled payment in InstalmentProgress.
class InstalmentProgressEntry extends $pb.GeneratedMessage {
  factory InstalmentProgressEntry({
    $core.int? number,
    $core.String? dueAt,
    $0.Money? amount,
    $core.String? status,
  }) {
    final result = InstalmentProgressEntry._();
    if (number != null) result.number = number;
    if (dueAt != null) result.dueAt = dueAt;
    if (amount != null) result.amount = amount;
    if (status != null) result.status = status;
    return result;
  }

  InstalmentProgressEntry._();

  factory InstalmentProgressEntry.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      InstalmentProgressEntry()..mergeFromBuffer(data, registry);
  factory InstalmentProgressEntry.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      InstalmentProgressEntry()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'InstalmentProgressEntry',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: InstalmentProgressEntry.$_createMessage)
    ..aI(1, _omitFieldNames ? '' : 'number')
    ..aOS(2, _omitFieldNames ? '' : 'dueAt')
    ..aOM<$0.Money>(3, _omitFieldNames ? '' : 'amount',
        subBuilder: $0.Money.$_createMessage)
    ..aOS(4, _omitFieldNames ? '' : 'status')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  InstalmentProgressEntry clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  InstalmentProgressEntry copyWith(
          void Function(InstalmentProgressEntry) updates) =>
      super.copyWith((message) => updates(message as InstalmentProgressEntry))
          as InstalmentProgressEntry;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use InstalmentProgressEntry() / InstalmentProgressEntry.new instead')
  static InstalmentProgressEntry create() => InstalmentProgressEntry._();
  static $pb.GeneratedMessage $_createMessage() => InstalmentProgressEntry._();
  @$core.override
  InstalmentProgressEntry createEmptyInstance() => InstalmentProgressEntry._();
  @$core.pragma('dart2js:noInline')
  static InstalmentProgressEntry getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<InstalmentProgressEntry>(
          InstalmentProgressEntry.$_createMessage);
  static InstalmentProgressEntry? _defaultInstance;

  @$pb.TagNumber(1)
  $core.int get number => $_getIZ(0);
  @$pb.TagNumber(1)
  set number($core.int value) => $_setSignedInt32(0, value);
  @$pb.TagNumber(1)
  $core.bool hasNumber() => $_has(0);
  @$pb.TagNumber(1)
  void clearNumber() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get dueAt => $_getSZ(1);
  @$pb.TagNumber(2)
  set dueAt($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasDueAt() => $_has(1);
  @$pb.TagNumber(2)
  void clearDueAt() => $_clearField(2);

  @$pb.TagNumber(3)
  $0.Money get amount => $_getN(2);
  @$pb.TagNumber(3)
  set amount($0.Money value) => $_setField(3, value);
  @$pb.TagNumber(3)
  $core.bool hasAmount() => $_has(2);
  @$pb.TagNumber(3)
  void clearAmount() => $_clearField(3);
  @$pb.TagNumber(3)
  $0.Money ensureAmount() => $_ensure(2);

  /// paid | part_paid | due | missed | upcoming
  @$pb.TagNumber(4)
  $core.String get status => $_getSZ(3);
  @$pb.TagNumber(4)
  set status($core.String value) => $_setString(3, value);
  @$pb.TagNumber(4)
  $core.bool hasStatus() => $_has(3);
  @$pb.TagNumber(4)
  void clearStatus() => $_clearField(4);
}

/// PaymentAlternative is a product page that takes the payment another way.
class PaymentAlternative extends $pb.GeneratedMessage {
  factory PaymentAlternative({
    $core.String? methodType,
    $core.String? label,
    $core.String? url,
  }) {
    final result = PaymentAlternative._();
    if (methodType != null) result.methodType = methodType;
    if (label != null) result.label = label;
    if (url != null) result.url = url;
    return result;
  }

  PaymentAlternative._();

  factory PaymentAlternative.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PaymentAlternative()..mergeFromBuffer(data, registry);
  factory PaymentAlternative.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      PaymentAlternative()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'PaymentAlternative',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: PaymentAlternative.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'methodType')
    ..aOS(2, _omitFieldNames ? '' : 'label')
    ..aOS(3, _omitFieldNames ? '' : 'url')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PaymentAlternative clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  PaymentAlternative copyWith(void Function(PaymentAlternative) updates) =>
      super.copyWith((message) => updates(message as PaymentAlternative))
          as PaymentAlternative;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated('Use PaymentAlternative() / PaymentAlternative.new instead')
  static PaymentAlternative create() => PaymentAlternative._();
  static $pb.GeneratedMessage $_createMessage() => PaymentAlternative._();
  @$core.override
  PaymentAlternative createEmptyInstance() => PaymentAlternative._();
  @$core.pragma('dart2js:noInline')
  static PaymentAlternative getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<PaymentAlternative>(
          PaymentAlternative.$_createMessage);
  static PaymentAlternative? _defaultInstance;

  /// Instrument class offered there (card, mobile_money, ...).
  @$pb.TagNumber(1)
  $core.String get methodType => $_getSZ(0);
  @$pb.TagNumber(1)
  set methodType($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasMethodType() => $_has(0);
  @$pb.TagNumber(1)
  void clearMethodType() => $_clearField(1);

  /// Payer-facing label, e.g. "Pay by card in USD (US$10)".
  @$pb.TagNumber(2)
  $core.String get label => $_getSZ(1);
  @$pb.TagNumber(2)
  set label($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasLabel() => $_has(1);
  @$pb.TagNumber(2)
  void clearLabel() => $_clearField(2);

  /// Absolute http(s) URL of the product page that opens that payment.
  @$pb.TagNumber(3)
  $core.String get url => $_getSZ(2);
  @$pb.TagNumber(3)
  set url($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasUrl() => $_has(2);
  @$pb.TagNumber(3)
  void clearUrl() => $_clearField(3);
}

class CreateCheckoutSessionResponse extends $pb.GeneratedMessage {
  factory CreateCheckoutSessionResponse({
    CheckoutSession? data,
  }) {
    final result = CreateCheckoutSessionResponse._();
    if (data != null) result.data = data;
    return result;
  }

  CreateCheckoutSessionResponse._();

  factory CreateCheckoutSessionResponse.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutSessionResponse()..mergeFromBuffer(data, registry);
  factory CreateCheckoutSessionResponse.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutSessionResponse()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CreateCheckoutSessionResponse',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CreateCheckoutSessionResponse.$_createMessage)
    ..aOM<CheckoutSession>(1, _omitFieldNames ? '' : 'data',
        subBuilder: CheckoutSession.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutSessionResponse clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutSessionResponse copyWith(
          void Function(CreateCheckoutSessionResponse) updates) =>
      super.copyWith(
              (message) => updates(message as CreateCheckoutSessionResponse))
          as CreateCheckoutSessionResponse;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CreateCheckoutSessionResponse() / CreateCheckoutSessionResponse.new instead')
  static CreateCheckoutSessionResponse create() =>
      CreateCheckoutSessionResponse._();
  static $pb.GeneratedMessage $_createMessage() =>
      CreateCheckoutSessionResponse._();
  @$core.override
  CreateCheckoutSessionResponse createEmptyInstance() =>
      CreateCheckoutSessionResponse._();
  @$core.pragma('dart2js:noInline')
  static CreateCheckoutSessionResponse getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CreateCheckoutSessionResponse>(
          CreateCheckoutSessionResponse.$_createMessage);
  static CreateCheckoutSessionResponse? _defaultInstance;

  @$pb.TagNumber(1)
  CheckoutSession get data => $_getN(0);
  @$pb.TagNumber(1)
  set data(CheckoutSession value) => $_setField(1, value);
  @$pb.TagNumber(1)
  $core.bool hasData() => $_has(0);
  @$pb.TagNumber(1)
  void clearData() => $_clearField(1);
  @$pb.TagNumber(1)
  CheckoutSession ensureData() => $_ensure(0);
}

class GetCheckoutSessionRequest extends $pb.GeneratedMessage {
  factory GetCheckoutSessionRequest({
    $core.String? ref,
  }) {
    final result = GetCheckoutSessionRequest._();
    if (ref != null) result.ref = ref;
    return result;
  }

  GetCheckoutSessionRequest._();

  factory GetCheckoutSessionRequest.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      GetCheckoutSessionRequest()..mergeFromBuffer(data, registry);
  factory GetCheckoutSessionRequest.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      GetCheckoutSessionRequest()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'GetCheckoutSessionRequest',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: GetCheckoutSessionRequest.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'ref')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  GetCheckoutSessionRequest clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  GetCheckoutSessionRequest copyWith(
          void Function(GetCheckoutSessionRequest) updates) =>
      super.copyWith((message) => updates(message as GetCheckoutSessionRequest))
          as GetCheckoutSessionRequest;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use GetCheckoutSessionRequest() / GetCheckoutSessionRequest.new instead')
  static GetCheckoutSessionRequest create() => GetCheckoutSessionRequest._();
  static $pb.GeneratedMessage $_createMessage() =>
      GetCheckoutSessionRequest._();
  @$core.override
  GetCheckoutSessionRequest createEmptyInstance() =>
      GetCheckoutSessionRequest._();
  @$core.pragma('dart2js:noInline')
  static GetCheckoutSessionRequest getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<GetCheckoutSessionRequest>(
          GetCheckoutSessionRequest.$_createMessage);
  static GetCheckoutSessionRequest? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get ref => $_getSZ(0);
  @$pb.TagNumber(1)
  set ref($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasRef() => $_has(0);
  @$pb.TagNumber(1)
  void clearRef() => $_clearField(1);
}

class GetCheckoutSessionResponse extends $pb.GeneratedMessage {
  factory GetCheckoutSessionResponse({
    CheckoutSession? data,
  }) {
    final result = GetCheckoutSessionResponse._();
    if (data != null) result.data = data;
    return result;
  }

  GetCheckoutSessionResponse._();

  factory GetCheckoutSessionResponse.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      GetCheckoutSessionResponse()..mergeFromBuffer(data, registry);
  factory GetCheckoutSessionResponse.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      GetCheckoutSessionResponse()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'GetCheckoutSessionResponse',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: GetCheckoutSessionResponse.$_createMessage)
    ..aOM<CheckoutSession>(1, _omitFieldNames ? '' : 'data',
        subBuilder: CheckoutSession.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  GetCheckoutSessionResponse clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  GetCheckoutSessionResponse copyWith(
          void Function(GetCheckoutSessionResponse) updates) =>
      super.copyWith(
              (message) => updates(message as GetCheckoutSessionResponse))
          as GetCheckoutSessionResponse;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use GetCheckoutSessionResponse() / GetCheckoutSessionResponse.new instead')
  static GetCheckoutSessionResponse create() => GetCheckoutSessionResponse._();
  static $pb.GeneratedMessage $_createMessage() =>
      GetCheckoutSessionResponse._();
  @$core.override
  GetCheckoutSessionResponse createEmptyInstance() =>
      GetCheckoutSessionResponse._();
  @$core.pragma('dart2js:noInline')
  static GetCheckoutSessionResponse getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<GetCheckoutSessionResponse>(
          GetCheckoutSessionResponse.$_createMessage);
  static GetCheckoutSessionResponse? _defaultInstance;

  @$pb.TagNumber(1)
  CheckoutSession get data => $_getN(0);
  @$pb.TagNumber(1)
  set data(CheckoutSession value) => $_setField(1, value);
  @$pb.TagNumber(1)
  $core.bool hasData() => $_has(0);
  @$pb.TagNumber(1)
  void clearData() => $_clearField(1);
  @$pb.TagNumber(1)
  CheckoutSession ensureData() => $_ensure(0);
}

class CancelCheckoutSessionRequest extends $pb.GeneratedMessage {
  factory CancelCheckoutSessionRequest({
    $core.String? ref,
  }) {
    final result = CancelCheckoutSessionRequest._();
    if (ref != null) result.ref = ref;
    return result;
  }

  CancelCheckoutSessionRequest._();

  factory CancelCheckoutSessionRequest.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CancelCheckoutSessionRequest()..mergeFromBuffer(data, registry);
  factory CancelCheckoutSessionRequest.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CancelCheckoutSessionRequest()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CancelCheckoutSessionRequest',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CancelCheckoutSessionRequest.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'ref')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CancelCheckoutSessionRequest clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CancelCheckoutSessionRequest copyWith(
          void Function(CancelCheckoutSessionRequest) updates) =>
      super.copyWith(
              (message) => updates(message as CancelCheckoutSessionRequest))
          as CancelCheckoutSessionRequest;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CancelCheckoutSessionRequest() / CancelCheckoutSessionRequest.new instead')
  static CancelCheckoutSessionRequest create() =>
      CancelCheckoutSessionRequest._();
  static $pb.GeneratedMessage $_createMessage() =>
      CancelCheckoutSessionRequest._();
  @$core.override
  CancelCheckoutSessionRequest createEmptyInstance() =>
      CancelCheckoutSessionRequest._();
  @$core.pragma('dart2js:noInline')
  static CancelCheckoutSessionRequest getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CancelCheckoutSessionRequest>(
          CancelCheckoutSessionRequest.$_createMessage);
  static CancelCheckoutSessionRequest? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get ref => $_getSZ(0);
  @$pb.TagNumber(1)
  set ref($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasRef() => $_has(0);
  @$pb.TagNumber(1)
  void clearRef() => $_clearField(1);
}

class CancelCheckoutSessionResponse extends $pb.GeneratedMessage {
  factory CancelCheckoutSessionResponse({
    CheckoutSession? data,
  }) {
    final result = CancelCheckoutSessionResponse._();
    if (data != null) result.data = data;
    return result;
  }

  CancelCheckoutSessionResponse._();

  factory CancelCheckoutSessionResponse.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CancelCheckoutSessionResponse()..mergeFromBuffer(data, registry);
  factory CancelCheckoutSessionResponse.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CancelCheckoutSessionResponse()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CancelCheckoutSessionResponse',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CancelCheckoutSessionResponse.$_createMessage)
    ..aOM<CheckoutSession>(1, _omitFieldNames ? '' : 'data',
        subBuilder: CheckoutSession.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CancelCheckoutSessionResponse clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CancelCheckoutSessionResponse copyWith(
          void Function(CancelCheckoutSessionResponse) updates) =>
      super.copyWith(
              (message) => updates(message as CancelCheckoutSessionResponse))
          as CancelCheckoutSessionResponse;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CancelCheckoutSessionResponse() / CancelCheckoutSessionResponse.new instead')
  static CancelCheckoutSessionResponse create() =>
      CancelCheckoutSessionResponse._();
  static $pb.GeneratedMessage $_createMessage() =>
      CancelCheckoutSessionResponse._();
  @$core.override
  CancelCheckoutSessionResponse createEmptyInstance() =>
      CancelCheckoutSessionResponse._();
  @$core.pragma('dart2js:noInline')
  static CancelCheckoutSessionResponse getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CancelCheckoutSessionResponse>(
          CancelCheckoutSessionResponse.$_createMessage);
  static CancelCheckoutSessionResponse? _defaultInstance;

  @$pb.TagNumber(1)
  CheckoutSession get data => $_getN(0);
  @$pb.TagNumber(1)
  set data(CheckoutSession value) => $_setField(1, value);
  @$pb.TagNumber(1)
  $core.bool hasData() => $_has(0);
  @$pb.TagNumber(1)
  void clearData() => $_clearField(1);
  @$pb.TagNumber(1)
  CheckoutSession ensureData() => $_ensure(0);
}

class CreateCheckoutLinkRequest extends $pb.GeneratedMessage {
  factory CreateCheckoutLinkRequest({
    $core.String? name,
    $core.String? description,
    $0.Money? amount,
    AmountOption? amountOption,
    $core.String? orderRef,
    $core.Iterable<$core.MapEntry<$core.String, $core.String>>? metadata,
    $core.String? returnUrl,
    $core.String? expiresAt,
    $core.String? cancelUrl,
  }) {
    final result = CreateCheckoutLinkRequest._();
    if (name != null) result.name = name;
    if (description != null) result.description = description;
    if (amount != null) result.amount = amount;
    if (amountOption != null) result.amountOption = amountOption;
    if (orderRef != null) result.orderRef = orderRef;
    if (metadata != null) result.metadata.addEntries(metadata);
    if (returnUrl != null) result.returnUrl = returnUrl;
    if (expiresAt != null) result.expiresAt = expiresAt;
    if (cancelUrl != null) result.cancelUrl = cancelUrl;
    return result;
  }

  CreateCheckoutLinkRequest._();

  factory CreateCheckoutLinkRequest.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutLinkRequest()..mergeFromBuffer(data, registry);
  factory CreateCheckoutLinkRequest.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutLinkRequest()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CreateCheckoutLinkRequest',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CreateCheckoutLinkRequest.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'name')
    ..aOS(2, _omitFieldNames ? '' : 'description')
    ..aOM<$0.Money>(3, _omitFieldNames ? '' : 'amount',
        subBuilder: $0.Money.$_createMessage)
    ..aE<AmountOption>(4, _omitFieldNames ? '' : 'amountOption',
        enumValues: AmountOption.values)
    ..aOS(5, _omitFieldNames ? '' : 'orderRef')
    ..m<$core.String, $core.String>(6, _omitFieldNames ? '' : 'metadata',
        entryClassName: 'CreateCheckoutLinkRequest.MetadataEntry',
        keyFieldType: $pb.PbFieldType.OS,
        valueFieldType: $pb.PbFieldType.OS,
        packageName: const $pb.PackageName('checkout.v1'))
    ..aOS(7, _omitFieldNames ? '' : 'returnUrl')
    ..aOS(8, _omitFieldNames ? '' : 'expiresAt')
    ..aOS(9, _omitFieldNames ? '' : 'cancelUrl')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutLinkRequest clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutLinkRequest copyWith(
          void Function(CreateCheckoutLinkRequest) updates) =>
      super.copyWith((message) => updates(message as CreateCheckoutLinkRequest))
          as CreateCheckoutLinkRequest;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CreateCheckoutLinkRequest() / CreateCheckoutLinkRequest.new instead')
  static CreateCheckoutLinkRequest create() => CreateCheckoutLinkRequest._();
  static $pb.GeneratedMessage $_createMessage() =>
      CreateCheckoutLinkRequest._();
  @$core.override
  CreateCheckoutLinkRequest createEmptyInstance() =>
      CreateCheckoutLinkRequest._();
  @$core.pragma('dart2js:noInline')
  static CreateCheckoutLinkRequest getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CreateCheckoutLinkRequest>(
          CreateCheckoutLinkRequest.$_createMessage);
  static CreateCheckoutLinkRequest? _defaultInstance;

  @$pb.TagNumber(1)
  $core.String get name => $_getSZ(0);
  @$pb.TagNumber(1)
  set name($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasName() => $_has(0);
  @$pb.TagNumber(1)
  void clearName() => $_clearField(1);

  @$pb.TagNumber(2)
  $core.String get description => $_getSZ(1);
  @$pb.TagNumber(2)
  set description($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasDescription() => $_has(1);
  @$pb.TagNumber(2)
  void clearDescription() => $_clearField(2);

  @$pb.TagNumber(3)
  $0.Money get amount => $_getN(2);
  @$pb.TagNumber(3)
  set amount($0.Money value) => $_setField(3, value);
  @$pb.TagNumber(3)
  $core.bool hasAmount() => $_has(2);
  @$pb.TagNumber(3)
  void clearAmount() => $_clearField(3);
  @$pb.TagNumber(3)
  $0.Money ensureAmount() => $_ensure(2);

  @$pb.TagNumber(4)
  AmountOption get amountOption => $_getN(3);
  @$pb.TagNumber(4)
  set amountOption(AmountOption value) => $_setField(4, value);
  @$pb.TagNumber(4)
  $core.bool hasAmountOption() => $_has(3);
  @$pb.TagNumber(4)
  void clearAmountOption() => $_clearField(4);

  @$pb.TagNumber(5)
  $core.String get orderRef => $_getSZ(4);
  @$pb.TagNumber(5)
  set orderRef($core.String value) => $_setString(4, value);
  @$pb.TagNumber(5)
  $core.bool hasOrderRef() => $_has(4);
  @$pb.TagNumber(5)
  void clearOrderRef() => $_clearField(5);

  @$pb.TagNumber(6)
  $pb.PbMap<$core.String, $core.String> get metadata => $_getMap(5);

  @$pb.TagNumber(7)
  $core.String get returnUrl => $_getSZ(6);
  @$pb.TagNumber(7)
  set returnUrl($core.String value) => $_setString(6, value);
  @$pb.TagNumber(7)
  $core.bool hasReturnUrl() => $_has(6);
  @$pb.TagNumber(7)
  void clearReturnUrl() => $_clearField(7);

  @$pb.TagNumber(8)
  $core.String get expiresAt => $_getSZ(7);
  @$pb.TagNumber(8)
  set expiresAt($core.String value) => $_setString(7, value);
  @$pb.TagNumber(8)
  $core.bool hasExpiresAt() => $_has(7);
  @$pb.TagNumber(8)
  void clearExpiresAt() => $_clearField(8);

  @$pb.TagNumber(9)
  $core.String get cancelUrl => $_getSZ(8);
  @$pb.TagNumber(9)
  set cancelUrl($core.String value) => $_setString(8, value);
  @$pb.TagNumber(9)
  $core.bool hasCancelUrl() => $_has(8);
  @$pb.TagNumber(9)
  void clearCancelUrl() => $_clearField(9);
}

/// ListPaymentMethodsRequest asks which rails a session with these
/// properties would be offered, so product apps can show choices or pick
/// methods[] before creating a session.
class ListPaymentMethodsRequest extends $pb.GeneratedMessage {
  factory ListPaymentMethodsRequest({
    $core.String? currency,
    $core.String? amount,
    $core.String? country,
    $core.Iterable<$core.String>? phones,
    $core.Iterable<$core.String>? methods,
    $core.Iterable<$core.MapEntry<$core.String, $core.String>>? metadata,
  }) {
    final result = ListPaymentMethodsRequest._();
    if (currency != null) result.currency = currency;
    if (amount != null) result.amount = amount;
    if (country != null) result.country = country;
    if (phones != null) result.phones.addAll(phones);
    if (methods != null) result.methods.addAll(methods);
    if (metadata != null) result.metadata.addEntries(metadata);
    return result;
  }

  ListPaymentMethodsRequest._();

  factory ListPaymentMethodsRequest.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      ListPaymentMethodsRequest()..mergeFromBuffer(data, registry);
  factory ListPaymentMethodsRequest.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      ListPaymentMethodsRequest()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'ListPaymentMethodsRequest',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: ListPaymentMethodsRequest.$_createMessage)
    ..aOS(1, _omitFieldNames ? '' : 'currency')
    ..aOS(2, _omitFieldNames ? '' : 'amount')
    ..aOS(3, _omitFieldNames ? '' : 'country')
    ..pPS(4, _omitFieldNames ? '' : 'phones')
    ..pPS(5, _omitFieldNames ? '' : 'methods')
    ..m<$core.String, $core.String>(6, _omitFieldNames ? '' : 'metadata',
        entryClassName: 'ListPaymentMethodsRequest.MetadataEntry',
        keyFieldType: $pb.PbFieldType.OS,
        valueFieldType: $pb.PbFieldType.OS,
        packageName: const $pb.PackageName('checkout.v1'))
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  ListPaymentMethodsRequest clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  ListPaymentMethodsRequest copyWith(
          void Function(ListPaymentMethodsRequest) updates) =>
      super.copyWith((message) => updates(message as ListPaymentMethodsRequest))
          as ListPaymentMethodsRequest;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use ListPaymentMethodsRequest() / ListPaymentMethodsRequest.new instead')
  static ListPaymentMethodsRequest create() => ListPaymentMethodsRequest._();
  static $pb.GeneratedMessage $_createMessage() =>
      ListPaymentMethodsRequest._();
  @$core.override
  ListPaymentMethodsRequest createEmptyInstance() =>
      ListPaymentMethodsRequest._();
  @$core.pragma('dart2js:noInline')
  static ListPaymentMethodsRequest getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<ListPaymentMethodsRequest>(
          ListPaymentMethodsRequest.$_createMessage);
  static ListPaymentMethodsRequest? _defaultInstance;

  /// ISO 4217 currency (empty = any).
  @$pb.TagNumber(1)
  $core.String get currency => $_getSZ(0);
  @$pb.TagNumber(1)
  set currency($core.String value) => $_setString(0, value);
  @$pb.TagNumber(1)
  $core.bool hasCurrency() => $_has(0);
  @$pb.TagNumber(1)
  void clearCurrency() => $_clearField(1);

  /// Decimal amount; filters whole-unit rails (empty = any).
  @$pb.TagNumber(2)
  $core.String get amount => $_getSZ(1);
  @$pb.TagNumber(2)
  set amount($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasAmount() => $_has(1);
  @$pb.TagNumber(2)
  void clearAmount() => $_clearField(2);

  /// ISO 3166-1 alpha-2 payer country (empty = unknown).
  @$pb.TagNumber(3)
  $core.String get country => $_getSZ(2);
  @$pb.TagNumber(3)
  set country($core.String value) => $_setString(2, value);
  @$pb.TagNumber(3)
  $core.bool hasCountry() => $_has(2);
  @$pb.TagNumber(3)
  void clearCountry() => $_clearField(3);

  /// Payer MSISDNs for phone-local rails.
  @$pb.TagNumber(4)
  $pb.PbList<$core.String> get phones => $_getList(3);

  /// Restrict to these keys (empty = all).
  @$pb.TagNumber(5)
  $pb.PbList<$core.String> get methods => $_getList(4);

  /// Metadata the session would carry (product_id enables product rails).
  @$pb.TagNumber(6)
  $pb.PbMap<$core.String, $core.String> get metadata => $_getMap(5);
}

class ListPaymentMethodsResponse extends $pb.GeneratedMessage {
  factory ListPaymentMethodsResponse({
    $core.Iterable<PaymentMethod>? data,
    $core.String? selected,
  }) {
    final result = ListPaymentMethodsResponse._();
    if (data != null) result.data.addAll(data);
    if (selected != null) result.selected = selected;
    return result;
  }

  ListPaymentMethodsResponse._();

  factory ListPaymentMethodsResponse.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      ListPaymentMethodsResponse()..mergeFromBuffer(data, registry);
  factory ListPaymentMethodsResponse.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      ListPaymentMethodsResponse()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'ListPaymentMethodsResponse',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: ListPaymentMethodsResponse.$_createMessage)
    ..pPM<PaymentMethod>(1, _omitFieldNames ? '' : 'data',
        subBuilder: PaymentMethod.$_createMessage)
    ..aOS(2, _omitFieldNames ? '' : 'selected')
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  ListPaymentMethodsResponse clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  ListPaymentMethodsResponse copyWith(
          void Function(ListPaymentMethodsResponse) updates) =>
      super.copyWith(
              (message) => updates(message as ListPaymentMethodsResponse))
          as ListPaymentMethodsResponse;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use ListPaymentMethodsResponse() / ListPaymentMethodsResponse.new instead')
  static ListPaymentMethodsResponse create() => ListPaymentMethodsResponse._();
  static $pb.GeneratedMessage $_createMessage() =>
      ListPaymentMethodsResponse._();
  @$core.override
  ListPaymentMethodsResponse createEmptyInstance() =>
      ListPaymentMethodsResponse._();
  @$core.pragma('dart2js:noInline')
  static ListPaymentMethodsResponse getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<ListPaymentMethodsResponse>(
          ListPaymentMethodsResponse.$_createMessage);
  static ListPaymentMethodsResponse? _defaultInstance;

  @$pb.TagNumber(1)
  $pb.PbList<PaymentMethod> get data => $_getList(0);

  /// Key the hosted page would preselect.
  @$pb.TagNumber(2)
  $core.String get selected => $_getSZ(1);
  @$pb.TagNumber(2)
  set selected($core.String value) => $_setString(1, value);
  @$pb.TagNumber(2)
  $core.bool hasSelected() => $_has(1);
  @$pb.TagNumber(2)
  void clearSelected() => $_clearField(2);
}

class CreateCheckoutLinkResponse extends $pb.GeneratedMessage {
  factory CreateCheckoutLinkResponse({
    CheckoutLink? data,
  }) {
    final result = CreateCheckoutLinkResponse._();
    if (data != null) result.data = data;
    return result;
  }

  CreateCheckoutLinkResponse._();

  factory CreateCheckoutLinkResponse.fromBuffer($core.List<$core.int> data,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutLinkResponse()..mergeFromBuffer(data, registry);
  factory CreateCheckoutLinkResponse.fromJson($core.String json,
          [$pb.ExtensionRegistry registry = $pb.ExtensionRegistry.EMPTY]) =>
      CreateCheckoutLinkResponse()..mergeFromJson(json, registry);

  static final $pb.BuilderInfo _i = $pb.BuilderInfo(
      _omitMessageNames ? '' : 'CreateCheckoutLinkResponse',
      package: const $pb.PackageName(_omitMessageNames ? '' : 'checkout.v1'),
      createEmptyInstance: CreateCheckoutLinkResponse.$_createMessage)
    ..aOM<CheckoutLink>(1, _omitFieldNames ? '' : 'data',
        subBuilder: CheckoutLink.$_createMessage)
    ..hasRequiredFields = false;

  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutLinkResponse clone() => deepCopy();
  @$core.Deprecated('See https://github.com/google/protobuf.dart/issues/998.')
  CreateCheckoutLinkResponse copyWith(
          void Function(CreateCheckoutLinkResponse) updates) =>
      super.copyWith(
              (message) => updates(message as CreateCheckoutLinkResponse))
          as CreateCheckoutLinkResponse;

  @$core.override
  $pb.BuilderInfo get info_ => _i;

  @$core.pragma('dart2js:noInline')
  @$core.Deprecated(
      'Use CreateCheckoutLinkResponse() / CreateCheckoutLinkResponse.new instead')
  static CreateCheckoutLinkResponse create() => CreateCheckoutLinkResponse._();
  static $pb.GeneratedMessage $_createMessage() =>
      CreateCheckoutLinkResponse._();
  @$core.override
  CreateCheckoutLinkResponse createEmptyInstance() =>
      CreateCheckoutLinkResponse._();
  @$core.pragma('dart2js:noInline')
  static CreateCheckoutLinkResponse getDefault() => _defaultInstance ??=
      $pb.GeneratedMessage.$_defaultFor<CreateCheckoutLinkResponse>(
          CreateCheckoutLinkResponse.$_createMessage);
  static CreateCheckoutLinkResponse? _defaultInstance;

  @$pb.TagNumber(1)
  CheckoutLink get data => $_getN(0);
  @$pb.TagNumber(1)
  set data(CheckoutLink value) => $_setField(1, value);
  @$pb.TagNumber(1)
  $core.bool hasData() => $_has(0);
  @$pb.TagNumber(1)
  void clearData() => $_clearField(1);
  @$pb.TagNumber(1)
  CheckoutLink ensureData() => $_ensure(0);
}

class CheckoutServiceApi {
  final $pb.RpcClient _client;

  CheckoutServiceApi(this._client);

  /// CreateCheckoutSession creates a single-use hosted payment session and
  /// returns the page URL the payer should be redirected to.
  $async.Future<CreateCheckoutSessionResponse> createCheckoutSession(
          $pb.ClientContext? ctx, CreateCheckoutSessionRequest request) =>
      _client.invoke<CreateCheckoutSessionResponse>(ctx, 'CheckoutService',
          'CreateCheckoutSession', request, CreateCheckoutSessionResponse());

  /// GetCheckoutSession returns the current state of a checkout session;
  /// merchants poll this as one source of payment truth.
  $async.Future<GetCheckoutSessionResponse> getCheckoutSession(
          $pb.ClientContext? ctx, GetCheckoutSessionRequest request) =>
      _client.invoke<GetCheckoutSessionResponse>(ctx, 'CheckoutService',
          'GetCheckoutSession', request, GetCheckoutSessionResponse());

  /// CancelCheckoutSession closes an unpaid session so it takes no payment
  /// (the merchant voided what it was for). A session whose payment may
  /// still succeed is never closed under it: its prompt is settled first,
  /// and a prompt still awaiting the payer is answered FailedPrecondition
  /// (retry later). Completed and expired sessions are returned as they
  /// are. The response carries the session's final state.
  $async.Future<CancelCheckoutSessionResponse> cancelCheckoutSession(
          $pb.ClientContext? ctx, CancelCheckoutSessionRequest request) =>
      _client.invoke<CancelCheckoutSessionResponse>(ctx, 'CheckoutService',
          'CancelCheckoutSession', request, CancelCheckoutSessionResponse());

  /// ListPaymentMethods returns the rails available for the caller's
  /// partition and the given currency / amount / locality.
  $async.Future<ListPaymentMethodsResponse> listPaymentMethods(
          $pb.ClientContext? ctx, ListPaymentMethodsRequest request) =>
      _client.invoke<ListPaymentMethodsResponse>(ctx, 'CheckoutService',
          'ListPaymentMethods', request, ListPaymentMethodsResponse());

  /// CreateCheckoutLink creates a reusable, shareable link that spawns a
  /// fresh checkout session per visitor.
  $async.Future<CreateCheckoutLinkResponse> createCheckoutLink(
          $pb.ClientContext? ctx, CreateCheckoutLinkRequest request) =>
      _client.invoke<CreateCheckoutLinkResponse>(ctx, 'CheckoutService',
          'CreateCheckoutLink', request, CreateCheckoutLinkResponse());
}

const $core.bool _omitFieldNames =
    $core.bool.fromEnvironment('protobuf.omit_field_names');
const $core.bool _omitMessageNames =
    $core.bool.fromEnvironment('protobuf.omit_message_names');
