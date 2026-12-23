package paypal

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type spec map[string]any

type listOf struct{}

type anyValue struct{}

func check(v any, s spec, at string) *apiError {
	m, ok := v.(map[string]any)
	if !ok {
		if v == nil && at == "" {
			return nil
		}
		return badRequest(at, "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		field := at + "/" + k
		want, known := s[k]
		if !known {
			return unsupported(field, field)
		}
		switch want := want.(type) {
		case spec:
			if err := check(m[k], want, field); err != nil {
				return err
			}
		case []spec:
			list, ok := m[k].([]any)
			if !ok {
				return badRequest(field, "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
			}
			for i, item := range list {
				if err := check(item, want[0], fmt.Sprintf("%s/%d", field, i)); err != nil {
					return err
				}
			}
		case anyValue:
		case listOf:
			if _, ok := m[k].([]any); !ok {
				return badRequest(field, "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
			}
		case nil:
			switch m[k].(type) {
			case map[string]any, []any:
				return badRequest(field, "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
			}
		}
	}
	return nil
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func obj(v any) object {
	m, _ := v.(map[string]any)
	return m
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func oneOf(m object, key, at string, values ...string) *apiError {
	v, ok := m[key]
	if !ok {
		return nil
	}
	s, _ := v.(string)
	for _, ok := range values {
		if s == ok {
			return nil
		}
	}
	return invalidValue(at+"/"+key, v)
}

var money = spec{"currency_code": nil, "value": nil}

var zeroDecimal = map[string]bool{"HUF": true, "JPY": true, "TWD": true}

var currencies = map[string]bool{"AUD": true, "BRL": true, "CAD": true, "CHF": true, "CNY": true, "CZK": true, "DKK": true, "EUR": true,
	"GBP": true, "HKD": true, "HUF": true, "ILS": true, "JPY": true, "MXN": true, "MYR": true, "NOK": true, "NZD": true, "PHP": true,
	"PLN": true, "RUB": true, "SEK": true, "SGD": true, "THB": true, "TWD": true, "USD": true}

var valuePattern = regexp.MustCompile(`^((-?[0-9]+)|(-?([0-9]+)?[.][0-9]+))$`)
var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

func requestedAmount(v any, at string, zero bool) (string, int64, *apiError) {
	refuse := func(field, issue, description string) (string, int64, *apiError) {
		return "", 0, failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/"+field, "body", issue, description))
	}
	if cur := str(obj(v), "currency_code"); currencyPattern.MatchString(cur) && !currencies[cur] {
		return refuse("currency_code", "INVALID_CURRENCY_CODE", "Currency code is invalid or is not currently supported. Please refer https://developer.paypal.com/api/rest/reference/currency-codes/ for list of supported currency codes.")
	}
	cur, n, err := amount(v, at)
	switch {
	case err != nil:
		return "", 0, err
	case zero && n < 0:
		return refuse("value", "CANNOT_BE_NEGATIVE", "Must be greater than or equal to 0. If the currency supports decimals, only two decimal place precision is supported.")
	case !zero && n <= 0:
		return refuse("value", "CANNOT_BE_ZERO_OR_NEGATIVE", "Must be greater than zero. If the currency supports decimals, only two decimal place precision is supported.")
	}
	return cur, n, nil
}

func paymentAmount(v any) (string, int64, *apiError) {
	m := obj(v)
	if value := str(m, "value"); zeroDecimal[str(m, "currency_code")] && valuePattern.MatchString(value) && strings.Contains(value, ".") {
		return "", 0, failure(422, "UNPROCESSABLE_ENTITY", detail("/amount/value", "body", "DECIMALS_NOT_SUPPORTED", "Currency does not support decimals."))
	}
	return requestedAmount(v, "/amount", false)
}

func amount(v any, at string) (string, int64, *apiError) {
	m := obj(v)
	if m == nil {
		return "", 0, missingField(at)
	}
	cur := str(m, "currency_code")
	if cur == "" {
		return "", 0, missingField(at + "/currency_code")
	}
	if !currencyPattern.MatchString(cur) {
		return "", 0, badRequest(at+"/currency_code", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	value := str(m, "value")
	if value == "" {
		return "", 0, missingField(at + "/value")
	}
	if !valuePattern.MatchString(value) || len(value) > 32 {
		return "", 0, badRequest(at+"/value", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	places := 2
	if zeroDecimal[cur] {
		places = 0
	}
	whole, frac, _ := strings.Cut(value, ".")
	if len(frac) > places {
		return "", 0, failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/value", "body", "DECIMAL_PRECISION",
			"If the currency supports decimals, only two decimal place precision is supported."))
	}
	frac += strings.Repeat("0", places-len(frac))
	negative := strings.HasPrefix(whole, "-")
	whole = strings.TrimPrefix(whole, "-")
	if whole == "" {
		whole = "0"
	}
	n, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil {
		return "", 0, badRequest(at+"/value", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	if negative {
		n = -n
	}
	return cur, n, nil
}

func format(cur string, n int64) string {
	if zeroDecimal[cur] {
		return strconv.FormatInt(n, 10)
	}
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf("%s%d.%02d", sign, n/100, n%100)
}

func moneyOf(cur string, n int64) object {
	return object{"currency_code": cur, "value": format(cur, n)}
}

func copyValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = copyValue(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = copyValue(x)
		}
		return out
	}
	return v
}

const hidden = "_doppel_"

func visible(o object) object {
	out := object{}
	for k, v := range o {
		if !strings.HasPrefix(k, hidden) {
			out[k] = copyValue(v)
		}
	}
	return out
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func link(href, rel, method string) object {
	return object{"href": href, "rel": rel, "method": method}
}
