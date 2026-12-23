package stripe

import (
	"fmt"
	"strings"
)

type authRule int

const (
	authNever authRule = iota
	authAlways
	authUnlessSetUp
	authOnSession
	authOnRequest
)

type testCard struct {
	brand, last4, funding, country string

	code, decline, message string
	attachable             bool
	auth                   authRule
	risk                   string
}

const (
	declinedMessage  = "Your card was declined."
	noFundsMessage   = "Your card has insufficient funds."
	expiredMessage   = "Your card has expired."
	badCVCMessage    = "Your card's security code is incorrect."
	processMessage   = "An error occurred while processing your card. Try again in a little bit."
	velocityMessage  = "Your card was declined for making repeated attempts too frequently or exceeding its amount limit."
	authNeededNotice = "Your card was declined. This transaction requires authentication."
	authFlagNotice   = "This payment required an authentication action to complete, but `error_on_requires_action` was set."
)

func declinedCard(last4, code, decline, message string) testCard {
	return testCard{brand: "visa", last4: last4, funding: "credit", country: "US", code: code, decline: decline, message: message}
}

func authCard(last4, country string, rule authRule) testCard {
	return testCard{brand: "visa", last4: last4, funding: "credit", country: country, auth: rule}
}

func authThenDecline(last4, country string, rule authRule, decline, message string) testCard {
	c := authCard(last4, country, rule)
	c.code, c.decline, c.message, c.attachable = "card_declined", decline, message, true
	return c
}

var testCards = map[string]testCard{
	"pm_card_visa":               {brand: "visa", last4: "4242", funding: "credit", country: "US"},
	"pm_card_visa_debit":         {brand: "visa", last4: "5556", funding: "debit", country: "US"},
	"pm_card_mastercard":         {brand: "mastercard", last4: "4444", funding: "credit", country: "US"},
	"pm_card_mastercard_debit":   {brand: "mastercard", last4: "8210", funding: "debit", country: "US"},
	"pm_card_mastercard_prepaid": {brand: "mastercard", last4: "5100", funding: "prepaid", country: "US"},
	"pm_card_amex":               {brand: "amex", last4: "8431", funding: "credit", country: "US"},
	"pm_card_discover":           {brand: "discover", last4: "1117", funding: "credit", country: "US"},
	"pm_card_diners":             {brand: "diners", last4: "0004", funding: "credit", country: "US"},
	"pm_card_unionpay":           {brand: "unionpay", last4: "0005", funding: "credit", country: "CN"},

	"pm_card_visa_cartesBancaires":                      {brand: "visa", last4: "1001", funding: "credit", country: "FR"},
	"pm_card_mastercard_cartesBancaires":                {brand: "mastercard", last4: "1001", funding: "credit", country: "FR"},
	"pm_card_visa_debit_eftposAuCoBranded":              {brand: "visa", last4: "0001", funding: "debit", country: "AU"},
	"pm_card_mastercard_debit_eftposAuCoBranded":        {brand: "mastercard", last4: "0080", funding: "debit", country: "AU"},
	"pm_card_debit_visaFsaProductCode":                  {brand: "visa", last4: "0072", funding: "debit", country: "US"},
	"pm_card_debit_visaHsaProductCode":                  {brand: "visa", last4: "0072", funding: "debit", country: "US"},
	"pm_card_mastercard_debit_mastercardFsaProductCode": {brand: "mastercard", last4: "8897", funding: "debit", country: "US"},
	"pm_card_bypassPending":                             {brand: "visa", last4: "0077", funding: "credit", country: "US"},
	"pm_card_bypassPendingInternational":                {brand: "visa", last4: "0278", funding: "credit", country: "IE"},

	"pm_card_avsLine1Fail": {brand: "visa", last4: "0028", funding: "credit", country: "US"},
	"pm_card_avsUnchecked": {brand: "visa", last4: "0044", funding: "credit", country: "US"},

	"pm_card_us":            {brand: "visa", last4: "4242", funding: "credit", country: "US"},
	"pm_card_ar":            {brand: "visa", last4: "0021", funding: "credit", country: "AR"},
	"pm_card_br":            {brand: "visa", last4: "0002", funding: "credit", country: "BR"},
	"pm_card_ca":            {brand: "visa", last4: "0000", funding: "credit", country: "CA"},
	"pm_card_cl":            {brand: "visa", last4: "0001", funding: "credit", country: "CL"},
	"pm_card_co":            {brand: "visa", last4: "0003", funding: "credit", country: "CO"},
	"pm_card_cr":            {brand: "visa", last4: "0005", funding: "credit", country: "CR"},
	"pm_card_ec":            {brand: "visa", last4: "0000", funding: "credit", country: "EC"},
	"pm_card_mx":            {brand: "visa", last4: "8001", funding: "credit", country: "MX"},
	"pm_card_pa":            {brand: "visa", last4: "0000", funding: "credit", country: "PA"},
	"pm_card_py":            {brand: "visa", last4: "0066", funding: "credit", country: "PY"},
	"pm_card_pe":            {brand: "visa", last4: "0068", funding: "credit", country: "PE"},
	"pm_card_uy":            {brand: "visa", last4: "0003", funding: "credit", country: "UY"},
	"pm_card_ae":            {brand: "visa", last4: "0001", funding: "credit", country: "AE"},
	"pm_card_ae_mastercard": {brand: "mastercard", last4: "0022", funding: "credit", country: "AE"},
	"pm_card_at":            {brand: "visa", last4: "0008", funding: "credit", country: "AT"},
	"pm_card_be":            {brand: "visa", last4: "0004", funding: "credit", country: "BE"},
	"pm_card_bg":            {brand: "visa", last4: "0000", funding: "credit", country: "BG"},
	"pm_card_by":            {brand: "visa", last4: "0005", funding: "credit", country: "BY"},
	"pm_card_hr":            {brand: "visa", last4: "0009", funding: "credit", country: "HR"},
	"pm_card_cy":            {brand: "visa", last4: "0008", funding: "credit", country: "CY"},
	"pm_card_cz":            {brand: "visa", last4: "0002", funding: "credit", country: "CZ"},
	"pm_card_dk":            {brand: "visa", last4: "0001", funding: "credit", country: "DK"},
	"pm_card_ee":            {brand: "visa", last4: "0009", funding: "credit", country: "EE"},
	"pm_card_fi":            {brand: "visa", last4: "0001", funding: "credit", country: "FI"},
	"pm_card_fr":            {brand: "visa", last4: "0003", funding: "credit", country: "FR"},
	"pm_card_de":            {brand: "visa", last4: "0016", funding: "credit", country: "DE"},
	"pm_card_gi":            {brand: "visa", last4: "0005", funding: "credit", country: "GI"},
	"pm_card_gr":            {brand: "visa", last4: "0030", funding: "credit", country: "GR"},
	"pm_card_hu":            {brand: "visa", last4: "0005", funding: "credit", country: "HU"},
	"pm_card_ie":            {brand: "visa", last4: "0005", funding: "credit", country: "IE"},
	"pm_card_it":            {brand: "visa", last4: "0008", funding: "credit", country: "IT"},
	"pm_card_lv":            {brand: "visa", last4: "0005", funding: "credit", country: "LV"},
	"pm_card_li":            {brand: "visa", last4: "0004", funding: "credit", country: "LI"},
	"pm_card_lt":            {brand: "visa", last4: "0000", funding: "credit", country: "LT"},
	"pm_card_lu":            {brand: "visa", last4: "0006", funding: "credit", country: "LU"},
	"pm_card_mt":            {brand: "visa", last4: "0007", funding: "credit", country: "MT"},
	"pm_card_nl":            {brand: "visa", last4: "0002", funding: "credit", country: "NL"},
	"pm_card_no":            {brand: "visa", last4: "0007", funding: "credit", country: "NO"},
	"pm_card_pl":            {brand: "visa", last4: "0005", funding: "credit", country: "PL"},
	"pm_card_pt":            {brand: "visa", last4: "0007", funding: "credit", country: "PT"},
	"pm_card_ro":            {brand: "visa", last4: "0001", funding: "credit", country: "RO"},
	"pm_card_si":            {brand: "visa", last4: "0006", funding: "credit", country: "SI"},
	"pm_card_sk":            {brand: "visa", last4: "0001", funding: "credit", country: "SK"},
	"pm_card_es":            {brand: "visa", last4: "0007", funding: "credit", country: "ES"},
	"pm_card_se":            {brand: "visa", last4: "0008", funding: "credit", country: "SE"},
	"pm_card_ch":            {brand: "visa", last4: "0009", funding: "credit", country: "CH"},
	"pm_card_gb":            {brand: "visa", last4: "0000", funding: "credit", country: "GB"},
	"pm_card_gb_debit":      {brand: "visa", last4: "0005", funding: "debit", country: "GB"},
	"pm_card_gb_mastercard": {brand: "mastercard", last4: "4449", funding: "credit", country: "GB"},
	"pm_card_au":            {brand: "visa", last4: "0006", funding: "credit", country: "AU"},
	"pm_card_cn":            {brand: "visa", last4: "0002", funding: "credit", country: "CN"},
	"pm_card_hk":            {brand: "visa", last4: "0004", funding: "credit", country: "HK"},
	"pm_card_in":            {brand: "visa", last4: "0008", funding: "credit", country: "IN"},
	"pm_card_jp":            {brand: "visa", last4: "0003", funding: "credit", country: "JP"},
	"pm_card_jcb":           {brand: "jcb", last4: "0000", funding: "credit", country: "JP"},
	"pm_card_my":            {brand: "visa", last4: "0002", funding: "credit", country: "MY"},
	"pm_card_nz":            {brand: "visa", last4: "0008", funding: "credit", country: "NZ"},
	"pm_card_sg":            {brand: "visa", last4: "0003", funding: "credit", country: "SG"},
	"pm_card_tw":            {brand: "visa", last4: "0008", funding: "credit", country: "TW"},
	"pm_card_th_credit":     {brand: "visa", last4: "0003", funding: "credit", country: "TH"},
	"pm_card_th_debit":      {brand: "visa", last4: "0008", funding: "debit", country: "TH"},

	"pm_card_visa_chargeDeclined":                      declinedCard("0002", "card_declined", "generic_decline", declinedMessage),
	"pm_card_visa_chargeDeclinedInsufficientFunds":     declinedCard("9995", "card_declined", "insufficient_funds", noFundsMessage),
	"pm_card_visa_chargeDeclinedLostCard":              declinedCard("9987", "card_declined", "lost_card", declinedMessage),
	"pm_card_visa_chargeDeclinedStolenCard":            declinedCard("9979", "card_declined", "stolen_card", declinedMessage),
	"pm_card_visa_chargeDeclinedVelocityLimitExceeded": declinedCard("6975", "card_declined", "card_velocity_exceeded", velocityMessage),
	"pm_card_chargeDeclinedExpiredCard":                declinedCard("0069", "expired_card", "", expiredMessage),
	"pm_card_chargeDeclinedIncorrectCvc":               declinedCard("0127", "incorrect_cvc", "", badCVCMessage),
	"pm_card_chargeDeclinedProcessingError":            declinedCard("0119", "processing_error", "", processMessage),
	"pm_card_chargeDeclinedFraudulent":                 declinedCard("0002", "card_declined", "fraudulent", declinedMessage),

	"pm_card_chargeDeclined":                  declinedCard("0002", "card_declined", "generic_decline", declinedMessage),
	"pm_card_chargeDeclinedInsufficientFunds": declinedCard("9995", "card_declined", "insufficient_funds", noFundsMessage),
	"pm_card_chargeDeclinedLostCard":          declinedCard("9987", "card_declined", "lost_card", declinedMessage),
	"pm_card_chargeDeclinedStolenCard":        declinedCard("9979", "card_declined", "stolen_card", declinedMessage),

	"pm_card_chargeCustomerFail": {brand: "visa", last4: "0341", funding: "credit", country: "US",
		code: "card_declined", decline: "generic_decline", message: declinedMessage, attachable: true},
	"pm_card_radarBlock": {brand: "visa", last4: "0019", funding: "credit", country: "US",
		code: "card_declined", decline: "generic_decline", message: declinedMessage, attachable: true, risk: "highest"},
	"pm_card_riskLevelElevated": {brand: "visa", last4: "9235", funding: "credit", country: "US", risk: "elevated"},

	"pm_card_authenticationRequired":                                authCard("3184", "DE", authAlways),
	"pm_card_authenticationRequiredOnSetup":                         authCard("3155", "FR", authUnlessSetUp),
	"pm_card_authenticationRequiredSetupForOffSession":              authCard("0446", "IT", authOnSession),
	"pm_card_threeDSecure2Required":                                 authCard("3220", "IE", authAlways),
	"pm_card_threeDSecureOptional":                                  authCard("3055", "US", authOnRequest),
	"pm_card_threeDSecureOptionalProcessingError":                   authCard("3097", "US", authNever),
	"pm_card_amex_threeDSecureNotSupported":                         {brand: "amex", last4: "0005", funding: "credit", country: "US"},
	"pm_card_authenticationRequiredChargeDeclinedInsufficientFunds": authThenDecline("3178", "GB", authUnlessSetUp, "insufficient_funds", noFundsMessage),
	"pm_card_threeDSecureRequiredChargeDeclined":                    authThenDecline("1629", "US", authAlways, "generic_decline", declinedMessage),
	"pm_card_threeDSecureRequiredProcessingError":                   authThenDecline("1280", "US", authNever, "generic_decline", declinedMessage),
}

var unsupportedCards = strings.Fields(`
	pm_card_riskLevelHighest pm_card_highFraudDisputeScore pm_card_highEfwScore pm_card_radarDynamicRiskThreshold
	pm_card_freeTrialAbuseBlock pm_card_adaptive3dsChallenge pm_card_cvcCheckFail pm_card_avsZipFail
	pm_card_cvcCheckFailElevatedRisk pm_card_avsZipFailElevatedRisk pm_card_avsFail
	pm_card_createDispute pm_card_createDisputeProductNotReceived pm_card_createDisputeInquiry pm_card_createIssuerFraudRecord
	pm_card_createMultipleDisputes pm_card_createCe3EligibleDispute pm_card_createComplianceDispute
	pm_card_createMastercardComplianceDispute pm_card_createAutoRepresentmentEligibleDispute
	pm_card_createRapidDisputeResolutionDispute pm_card_createCe3BlockDispute pm_card_createEthocaAlert
	pm_card_pendingRefund pm_card_refundFail`)

var unsupportedMethods = []string{"pm_usBankAccount_", "pm_bacsDebit_", "pm_auBecsDebit_"}

const (
	cardToken = hidden + "test_card"
	cardSetUp = hidden + "set_up"
)

func unknownPaymentMethod(pm, param string) *apiError {
	known := contains(unsupportedCards, pm)
	for _, prefix := range unsupportedMethods {
		known = known || strings.HasPrefix(pm, prefix)
	}
	if known {
		return fail(400, "invalid_request_error", "", param,
			fmt.Sprintf("doppel's fake Stripe does not support %s=%s; use pm_card_visa for a payment that just succeeds", param, pm))
	}
	return fail(400, "invalid_request_error", "resource_missing", param, fmt.Sprintf("No such PaymentMethod: '%s'", pm))
}

func (f *Fake) cardFor(pm, param string) (testCard, object, *apiError) {
	if card, ok := testCards[pm]; ok {
		return card, nil, nil
	}
	obj, ok := f.data.Objects[pm]
	if !ok || obj["object"] != "payment_method" || !f.visible(obj) {
		return testCard{}, nil, unknownPaymentMethod(pm, param)
	}
	token, _ := obj[cardToken].(string)
	return testCards[token], obj, nil
}

func (c testCard) needsAuth(pm object, offSession, requested bool) bool {
	switch c.auth {
	case authAlways:
		return true
	case authUnlessSetUp:
		return pm == nil || pm[cardSetUp] != true
	case authOnSession:
		return !offSession
	case authOnRequest:
		return requested
	}
	return false
}

func (c testCard) declines() bool { return c.code != "" }

func (c testCard) failure() object {
	return cardError(c.code, c.decline, c.message)
}

func cardError(code, decline, message string) object {
	e := object{"type": "card_error", "code": code, "message": message}
	if decline != "" {
		e["decline_code"] = decline
	}
	return e
}

func (c testCard) outcome() object {
	switch {
	case c.risk == "highest":
		return object{"type": "blocked", "network_status": "not_sent_to_network", "reason": "highest_risk_level",
			"risk_level": "highest", "seller_message": "Stripe blocked this payment as too risky."}
	case c.declines():
		reason := c.decline
		if reason == "" {
			reason = c.code
		}
		return object{"type": "issuer_declined", "network_status": "declined_by_network", "reason": reason,
			"risk_level": "normal", "seller_message": "The bank did not return any further details with this decline."}
	case c.risk != "":
		return object{"type": "authorized", "network_status": "approved_by_network", "reason": nil,
			"risk_level": c.risk, "seller_message": "Payment complete."}
	}
	return nil
}
