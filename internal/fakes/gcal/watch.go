package gcal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type channel struct {
	ID          string `json:"id"`
	ResourceID  string `json:"resourceId"`
	Resource    string `json:"resource"`
	ResourceURI string `json:"resourceUri"`
	Address     string `json:"address"`
	Token       string `json:"token,omitempty"`
	Expiration  int64  `json:"expiration"`
	Messages    int64  `json:"messages"`
}

const defaultChannelLife = 7 * 24 * time.Hour

func (f *Fake) watch(q url.Values, raw []byte, resource, uri string) reply {
	if rep := checkParams(q, "maxResults", "minAccessRole", "showDeleted", "showHidden", "singleEvents", "timeMin", "timeMax",
		"orderBy", "q", "eventTypes", "timeZone", "updatedMin", "iCalUID", "alwaysIncludeEmail", "maxAttendees", "pageToken",
		"privateExtendedProperty", "sharedExtendedProperty", "showHiddenInvitations", "syncToken"); rep != nil {
		return *rep
	}
	var body struct {
		ID         string            `json:"id"`
		Type       string            `json:"type"`
		Address    string            `json:"address"`
		Token      string            `json:"token"`
		Expiration json.Number       `json:"expiration"`
		Params     map[string]string `json:"params"`
		Payload    bool              `json:"payload"`
		Kind       string            `json:"kind"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return apiError(400, "parseError", "Parse Error")
	}
	switch {
	case body.ID == "":
		return apiError(400, "required", "Required channel id.")
	case body.Type != "web_hook" && body.Type != "webhook":
		return invalid(fmt.Sprintf("Invalid channel type: %q (web_hook)", body.Type))
	case body.Address == "":
		return apiError(400, "required", "Required channel address.")
	case body.Payload:
		return unsupported("channels with payload")
	}
	u, err := url.Parse(body.Address)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return apiError(400, "push.webhookUrlNotHttps", "WebHook callback must be HTTPS: "+body.Address)
	}
	for _, ch := range f.data.Channels {
		if ch.ID == body.ID {
			return apiError(400, "channelIdNotUnique", "Channel id not unique")
		}
	}
	exp := f.now().Add(defaultChannelLife).UnixMilli()
	if body.Expiration != "" {
		n, err := body.Expiration.Int64()
		if err != nil {
			return invalid("Invalid channel expiration.")
		}
		exp = n
	}
	if ttl := body.Params["ttl"]; ttl != "" {
		n, err := strconv.ParseInt(ttl, 10, 64)
		if err != nil || n < 1 {
			return invalid("Invalid ttl.")
		}
		exp = f.now().Add(time.Duration(n) * time.Second).UnixMilli()
	}
	ch := &channel{ID: body.ID, ResourceID: fmt.Sprintf("doppelres%016d", f.data.next()), Resource: resource, ResourceURI: uri,
		Address: body.Address, Token: body.Token, Expiration: exp}
	f.data.Channels = append(f.data.Channels, ch)
	f.push(ch, "sync")
	out := map[string]any{"kind": "api#channel", "id": ch.ID, "resourceId": ch.ResourceID, "resourceUri": ch.ResourceURI,
		"expiration": strconv.FormatInt(ch.Expiration, 10)}
	if ch.Token != "" {
		out["token"] = ch.Token
	}
	return jsonReply(200, out)
}

func (f *Fake) stopChannel(q url.Values, raw []byte) reply {
	if rep := checkParams(q); rep != nil {
		return *rep
	}
	var body struct {
		ID         string `json:"id"`
		ResourceID string `json:"resourceId"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return apiError(400, "parseError", "Parse Error")
	}
	for i, ch := range f.data.Channels {
		if ch.ID == body.ID && ch.ResourceID == body.ResourceID {
			f.data.Channels = append(f.data.Channels[:i], f.data.Channels[i+1:]...)
			return reply{status: 204}
		}
	}
	return apiError(404, "notFound", fmt.Sprintf("Channel '%s' not found for project '%s'", body.ID, "doppel"))
}

func (f *Fake) notifyEvents(calID string) { f.notify("events:" + calID) }

func (f *Fake) notifyList(email string) { f.notify("calendarList:" + email) }

func (f *Fake) notify(resource string) {
	for _, ch := range f.data.Channels {
		if ch.Resource == resource && ch.Expiration > f.now().UnixMilli() {
			f.push(ch, "exists")
		}
	}
}

func (f *Fake) push(ch *channel, state string) {
	ch.Messages++
	headers := map[string]string{
		"X-Goog-Channel-Id":         ch.ID,
		"X-Goog-Channel-Expiration": time.UnixMilli(ch.Expiration).UTC().Format(http.TimeFormat),
		"X-Goog-Message-Number":     strconv.FormatInt(ch.Messages, 10),
		"X-Goog-Resource-Id":        ch.ResourceID,
		"X-Goog-Resource-State":     state,
		"X-Goog-Resource-Uri":       ch.ResourceURI,
	}
	if ch.Token != "" {
		headers["X-Goog-Channel-Token"] = ch.Token
	}
	address := ch.Address
	recorded := f.recorded
	f.hooks.Push(func() {
		if recorded != nil {
			<-recorded
		}
		f.deliver(address, headers)
	})
}

func (f *Fake) deliver(address string, headers map[string]string) {
	f.appMu.Lock()
	base := f.appBase
	client := &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport, CheckRedirect: f.client.CheckRedirect}
	f.appMu.Unlock()
	u, _ := url.Parse(address)
	recorded := map[string]any{}
	for k, v := range headers {
		recorded[k] = v
	}
	call := record.Call{Service: service, Kind: record.Webhook, Method: "POST", Path: u.Path, Headers: recorded}
	if u.RawQuery != "" {
		call.Query = record.Form(u.Query())
	}
	if base == "" {
		call.Response = "delivery failed: doppel gave the fake no app address"
		f.rec.Add(call)
		return
	}
	req, err := http.NewRequest("POST", base+u.RequestURI(), nil)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "APIs-Google; (+https://developers.google.com/webmasters/APIs-Google.html)")
	resp, err := client.Do(req)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return
	}
	body := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil || len(body) > 1<<20 {
			break
		}
	}
	resp.Body.Close()
	call.Status = resp.StatusCode
	call.Response = record.Body(resp.Header.Get("Content-Type"), body)
	f.rec.Add(call)
}
