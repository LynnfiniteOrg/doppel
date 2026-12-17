package stripe

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

var endpointSpec = spec{"url": nil, "enabled_events": free, "description": nil, "metadata": free,
	"api_version": nil, "connect": nil}

var endpointEvents = strings.Fields(webhookEventTypes)

func endpointParams(p object, create bool) (object, *apiError) {
	s := endpointSpec
	if !create {
		s = spec{"url": nil, "enabled_events": free, "description": nil, "metadata": free, "disabled": nil}
	}
	if err := check(p, s); err != nil {
		return nil, err
	}
	out := object{}
	if create || p["url"] != nil {
		link := str(p, "url")
		if link == "" {
			return nil, invalid("url", "Missing required param: url.")
		}
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			return nil, fail(400, "invalid_request_error", "url_invalid", "url", "Not a valid URL")
		}
		out["url"] = link
	}
	if create || p["enabled_events"] != nil {
		if err := checkoutStringList(p["enabled_events"], "enabled_events"); err != nil {
			return nil, err
		}
		events := []any{}
		for i, event := range strings_(p["enabled_events"]) {
			if event != "*" && !contains(endpointEvents, event) {
				name := fmt.Sprintf("enabled_events[%d]", i)
				return nil, fail(400, "invalid_request_error", "parameter_invalid_string", name,
					fmt.Sprintf("Invalid %s: %s is not an event type", name, event))
			}
			events = append(events, event)
		}
		out["enabled_events"] = events
	}
	if disabled, set, err := boolParam(p, "disabled"); err != nil {
		return nil, err
	} else if set {
		out["status"] = "enabled"
		if disabled {
			out["status"] = "disabled"
		}
	}
	if connect, set, err := boolParam(p, "connect"); err != nil {
		return nil, err
	} else if set {
		out[hidden+"connect"] = connect
	}
	if version := str(p, "api_version"); version != "" && version != "2020-08-27" {
		return nil, unsupportedValue("api_version", version)
	}
	if d, ok := p["description"].(string); ok {
		out["description"] = nullable(d)
	}
	return out, nil
}

func (f *Fake) createEndpoint(p object) (object, *apiError) {
	values, err := endpointParams(p, true)
	if err != nil {
		return nil, err
	}
	id := f.newID("we")
	digest := sha256.Sum256([]byte(WebhookSecret + "/" + id))
	secret := fmt.Sprintf("whsec_%x", digest[:])
	e := object{"id": id, "object": "webhook_endpoint", "api_version": nullable(str(p, "api_version")), "application": nil,
		"created": f.now(), "description": nil, "enabled_events": []any{}, "livemode": false, "metadata": metadata(p), "status": "enabled", hidden + "secret": secret}
	for k, v := range values {
		e[k] = v
	}
	f.data.Objects[id] = e
	response := copyValue(e).(object)
	response["secret"] = secret
	return response, nil
}

func (f *Fake) updateEndpoint(id string, p object) (object, *apiError) {
	e, err := f.getKind("webhook_endpoint", id)
	if err != nil {
		return nil, err
	}
	values, err := endpointParams(p, false)
	if err != nil {
		return nil, err
	}
	for k, v := range values {
		e[k] = v
	}
	mergeMetadata(e, p)
	return e, nil
}

func (f *Fake) deleteEndpoint(id string, p object) (object, *apiError) {
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	if _, err := f.getKind("webhook_endpoint", id); err != nil {
		return nil, err
	}
	delete(f.data.Objects, id)
	return object{"id": id, "object": "webhook_endpoint", "deleted": true}, nil
}

func (f *Fake) SetAppTarget(base string, transport http.RoundTripper) {
	f.webhookMu.Lock()
	f.appBase = strings.TrimSuffix(base, "/")
	f.client.Transport = transport
	f.webhookMu.Unlock()
}

type endpointDelivery struct{ url, secret, version string }

func webhookOrigin(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (f *Fake) eventRecipients(typ, account string) []endpointDelivery {
	endpoints := f.allOfKind("we", "webhook_endpoint")
	f.webhookMu.Lock()
	base, fallback := f.appBase, f.webhook
	if account != "" {
		fallback = f.connectWebhook
	}
	f.webhookMu.Unlock()
	if len(endpoints) == 0 {
		return []endpointDelivery{{url: fallback, secret: WebhookSecret, version: "doppel-fake"}}
	}
	var out []endpointDelivery
	for i := len(endpoints) - 1; i >= 0; i-- {
		e := endpoints[i]
		if e["status"] != "enabled" || (!contains(strings_(e["enabled_events"]), typ) && !contains(strings_(e["enabled_events"]), "*")) ||
			(e[hidden+"connect"] == true) != (account != "") {
			continue
		}
		if base == "" {
			continue
		}
		u, _ := url.Parse(str(e, "url"))
		version := str(e, "api_version")
		if version == "" {
			version = "2020-08-27"
		}
		out = append(out, endpointDelivery{url: base + u.RequestURI(), secret: str(e, hidden+"secret"), version: version})
	}
	return out
}
