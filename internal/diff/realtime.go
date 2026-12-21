package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type responseKind int

const (
	respStrict responseKind = iota
	respStaticAsset
	respRealtimeGET
)

type responseMeta struct {
	kind       responseKind
	bucket     string
	orderLabel string
	strictKey  bool
}

type eioPathPlan struct {
	stripKeepalives   bool
	noisyQuerySid     bool
	noisyQueryT       bool
	noisyHandshakeSid bool
	noisyConnectSid   bool
	noisyEncoding     bool
}

type ssePathPlan struct {
	stripComments bool
	stripID       bool
	stripRetry    bool
}

type eioPacket struct {
	keepalive  bool
	packetType string
	namespace  string
	event      string
	ackID      string
	hasAckID   bool
	payload    any
	hasPayload bool
	args       []any
	rawSid     string
	hasSid     bool
}

type parsedEIOCall struct {
	method      string
	path        string
	eio         string
	querySid    string
	hasQuerySid bool
	queryT      string
	hasQueryT   bool
	extraQuery  map[string]any
	packets     []eioPacket
}

type sseEvent struct {
	event    string
	data     any
	id       string
	hasID    bool
	retry    string
	hasRetry bool
}

type parsedSSECall struct {
	method      string
	path        string
	events      []sseEvent
	comments    []string
	hasComments bool
}

func (r *Report) compareResponses(a, b, c []map[string]any, aCalls, bCalls, cCalls []record.Call, haveControl bool) []ItemDiff {
	if !haveControl || slices.EqualFunc(a, c, identicalObject) {
		return r.compareItems("responses", a, b, c, haveControl, callIdentity)
	}

	aApp := appResponseCalls(aCalls)
	bApp := appResponseCalls(bCalls)
	cApp := appResponseCalls(cCalls)

	eioPlans := r.detectEIOPlans(a, c)
	ssePlans := r.detectSSEPlans(a, c, aApp, cApp, eioPlans)

	aItems, aMeta := transformResponses(a, aApp, eioPlans, ssePlans)
	cItems, _ := transformResponses(c, cApp, eioPlans, ssePlans)
	bItems, bMeta := transformResponses(b, bApp, eioPlans, ssePlans)

	hasRealtime := len(eioPlans) > 0 || len(ssePlans) > 0
	hasEligibleAssets := anyStaticAsset(aMeta)

	if !hasRealtime && !hasEligibleAssets {
		return r.compareItems("responses", a, b, c, true, callIdentity)
	}

	ea := realtimeItemEntries(aItems)
	eb := realtimeItemEntries(bItems)
	ec := realtimeItemEntries(cItems)

	partner, ambiguous := r.learnWithPartners("responses", ea, ec, pathsCompatible)
	r.noiseNames(func(e *entry, leaf string) string {
		if strings.HasPrefix(leaf, "path/") {
			leaf = "(path id)"
		}
		return "responses: " + itemWhere(e) + " " + leaf
	}, ea)

	unorderedBuckets, isolatedBuckets := r.detectOrderInstability(ea, ec, aMeta, partner, ambiguous, eioPlans, ssePlans)
	if len(unorderedBuckets) == 0 && len(isolatedBuckets) == 0 {
		return r.compareEntrySlices("responses", ea, eb, responseIdentity)
	}

	return r.comparePartitionedResponses(ea, eb, aMeta, bMeta, unorderedBuckets, isolatedBuckets)
}

func appResponseCalls(calls []record.Call) []record.Call {
	var out []record.Call
	for _, c := range calls {
		if c.Service == "app" {
			out = append(out, c)
		}
	}
	return out
}

func anyStaticAsset(metas []responseMeta) bool {
	for _, m := range metas {
		if m.kind == respStaticAsset {
			return true
		}
	}
	return false
}

func (r *Report) addNoise(names ...string) {
	seen := make(map[string]bool, len(r.Noise))
	for _, n := range r.Noise {
		seen[n] = true
	}
	for _, n := range names {
		if n != "" && !seen[n] {
			seen[n] = true
			r.Noise = append(r.Noise, n)
		}
	}
}

func queryString(q map[string]any, key string) (string, bool) {
	v, ok := q[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func isEIOPollingQuery(item map[string]any) (string, map[string]any, bool) {
	method, _ := item["method"].(string)
	if method != "GET" && method != "POST" {
		return "", nil, false
	}
	status, ok := item["status"].(int)
	if !ok || status != 200 {
		return "", nil, false
	}
	q, ok := item["query"].(map[string]any)
	if !ok {
		return "", nil, false
	}
	eio, ok := queryString(q, "EIO")
	if !ok || (eio != "3" && eio != "4") {
		return "", nil, false
	}
	transport, ok := queryString(q, "transport")
	if !ok || transport != "polling" {
		return "", nil, false
	}
	return eio, q, true
}

func parseEIOCall(item map[string]any) (parsedEIOCall, bool) {
	eio, q, ok := isEIOPollingQuery(item)
	if !ok {
		return parsedEIOCall{}, false
	}
	method, _ := item["method"].(string)
	p, _ := item["path"].(string)
	parsed := parsedEIOCall{method: method, path: p, eio: eio}

	for k, v := range q {
		switch k {
		case "EIO", "transport":
		case "sid":
			s, ok := v.(string)
			if !ok || s == "" {
				return parsedEIOCall{}, false
			}
			parsed.querySid, parsed.hasQuerySid = s, true
		case "t":
			s, ok := v.(string)
			if !ok || s == "" {
				return parsedEIOCall{}, false
			}
			parsed.queryT, parsed.hasQueryT = s, true
		default:
			if parsed.extraQuery == nil {
				parsed.extraQuery = map[string]any{}
			}
			parsed.extraQuery[k] = v
		}
	}

	var body string
	if method == "POST" {
		resp, ok := item["response"].(string)
		if !ok || resp != "ok" {
			return parsedEIOCall{}, false
		}
		req, ok := item["request"].(string)
		if !ok || req == "" {
			return parsedEIOCall{}, false
		}
		body = req
	} else {
		resp, ok := item["response"].(string)
		if !ok || resp == "" {
			return parsedEIOCall{}, false
		}
		body = resp
	}

	rawPackets, ok := splitEIOFrames(eio, body)
	if !ok || len(rawPackets) == 0 {
		return parsedEIOCall{}, false
	}
	packets := make([]eioPacket, 0, len(rawPackets))
	for _, raw := range rawPackets {
		pkt, ok := parseEIOPacket(raw)
		if !ok {
			return parsedEIOCall{}, false
		}
		packets = append(packets, pkt)
	}
	parsed.packets = packets
	return parsed, true
}

func splitEIOFrames(eio, body string) ([]string, bool) {
	if body == "" {
		return nil, false
	}
	if eio == "4" {
		parts := strings.Split(body, "\x1e")
		for _, p := range parts {
			if p == "" {
				return nil, false
			}
		}
		return parts, true
	}

	var out []string
	i := 0
	for i < len(body) {
		if body[i] < '1' || body[i] > '9' {
			return nil, false
		}
		colon := strings.IndexByte(body[i:], ':')
		if colon <= 0 {
			return nil, false
		}
		n, err := strconv.Atoi(body[i : i+colon])
		if err != nil || n <= 0 {
			return nil, false
		}
		start := i + colon + 1
		pos := start
		units := 0
		for units < n {
			if pos >= len(body) {
				return nil, false
			}
			r, size := utf8.DecodeRuneInString(body[pos:])
			if r == utf8.RuneError && size == 1 {
				return nil, false
			}
			if r > 0xFFFF {
				units += 2
			} else {
				units++
			}
			pos += size
		}
		if units != n {
			return nil, false
		}
		out = append(out, body[start:pos])
		i = pos
	}
	return out, len(out) > 0
}

func parseEIOPacket(raw string) (eioPacket, bool) {
	if raw == "" {
		return eioPacket{}, false
	}
	switch raw[0] {
	case '0':
		val, ok := decodeJSONValue(raw[1:])
		if !ok {
			return eioPacket{}, false
		}
		obj, ok := val.(map[string]any)
		if !ok {
			return eioPacket{}, false
		}
		pkt := eioPacket{packetType: "open", namespace: "/", payload: obj, hasPayload: true}
		if sid, ok := obj["sid"].(string); ok && sid != "" {
			pkt.rawSid, pkt.hasSid = sid, true
		}
		return pkt, true
	case '1':
		if len(raw) != 1 {
			return eioPacket{}, false
		}
		return eioPacket{packetType: "close", namespace: "/"}, true
	case '2':
		return eioPacket{keepalive: true, packetType: "ping"}, true
	case '3':
		return eioPacket{keepalive: true, packetType: "pong"}, true
	case '5':
		if len(raw) != 1 {
			return eioPacket{}, false
		}
		return eioPacket{keepalive: true, packetType: "upgrade"}, true
	case '6':
		if len(raw) != 1 {
			return eioPacket{}, false
		}
		return eioPacket{keepalive: true, packetType: "noop"}, true
	case 'b':
		if len(raw) == 1 {
			return eioPacket{}, false
		}
		return eioPacket{packetType: "binary", namespace: "/", payload: raw[1:], hasPayload: true}, true
	case '4':
		return parseSIOPacket(raw[1:])
	default:
		return eioPacket{}, false
	}
}

func parseSIOPacket(raw string) (eioPacket, bool) {
	if raw == "" {
		return eioPacket{}, false
	}
	sioType := raw[0]
	rest := raw[1:]
	pkt := eioPacket{namespace: "/"}

	if sioType == '5' || sioType == '6' {
		dash := strings.IndexByte(rest, '-')
		if dash <= 0 {
			return eioPacket{}, false
		}
		for i := range dash {
			if rest[i] < '0' || rest[i] > '9' {
				return eioPacket{}, false
			}
		}
		rest = rest[dash+1:]
	}

	if strings.HasPrefix(rest, "/") {
		if comma := strings.IndexByte(rest, ','); comma >= 0 {
			pkt.namespace = rest[:comma]
			rest = rest[comma+1:]
		} else if sioType == '0' || sioType == '1' {
			if strings.ContainsAny(rest, " \t\r\n") {
				return eioPacket{}, false
			}
			pkt.namespace = rest
			rest = ""
		} else {
			return eioPacket{}, false
		}
	}

	if sioType == '2' || sioType == '3' || sioType == '5' || sioType == '6' {
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits > 0 {
			pkt.ackID, pkt.hasAckID = rest[:digits], true
			rest = rest[digits:]
		}
	}

	switch sioType {
	case '0':
		pkt.packetType = "connect"
		if rest != "" {
			val, ok := decodeJSONValue(rest)
			if !ok {
				return eioPacket{}, false
			}
			obj, ok := val.(map[string]any)
			if !ok {
				return eioPacket{}, false
			}
			pkt.payload, pkt.hasPayload = obj, true
			if sid, ok := obj["sid"].(string); ok && sid != "" {
				pkt.rawSid, pkt.hasSid = sid, true
			}
		}
		return pkt, true
	case '1':
		if rest != "" {
			return eioPacket{}, false
		}
		pkt.packetType = "disconnect"
		return pkt, true
	case '2', '5':
		pkt.packetType = "event"
		if sioType == '5' {
			pkt.packetType = "binary_event"
		}
		val, ok := decodeJSONValue(rest)
		if !ok {
			return eioPacket{}, false
		}
		arr, ok := val.([]any)
		if !ok || len(arr) == 0 {
			return eioPacket{}, false
		}
		name, ok := arr[0].(string)
		if !ok || name == "" {
			return eioPacket{}, false
		}
		pkt.event = name
		switch len(arr) {
		case 1:
		case 2:
			pkt.payload, pkt.hasPayload = arr[1], true
		default:
			pkt.args = arr[1:]
		}
		return pkt, true
	case '3', '6':
		pkt.packetType = "ack"
		if sioType == '6' {
			pkt.packetType = "binary_ack"
		}
		val, ok := decodeJSONValue(rest)
		if !ok {
			return eioPacket{}, false
		}
		arr, ok := val.([]any)
		if !ok {
			return eioPacket{}, false
		}
		pkt.payload, pkt.hasPayload = arr, true
		return pkt, true
	case '4':
		pkt.packetType = "connect_error"
		val, ok := decodeJSONValue(rest)
		if !ok {
			return eioPacket{}, false
		}
		pkt.payload, pkt.hasPayload = val, true
		return pkt, true
	default:
		return eioPacket{}, false
	}
}

func decodeJSONValue(s string) (any, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return v, true
}

func (r *Report) detectEIOPlans(a, c []map[string]any) map[string]*eioPathPlan {
	type sideData struct {
		raw      []map[string]any
		parsed   []parsedEIOCall
		bad      bool
		qSids    []string
		qTs      []string
		openSids []string
		connSids []string
		kaCount  int
		encVals  []string
	}
	collect := func(items []map[string]any) map[string]*sideData {
		byPath := map[string]*sideData{}
		for _, item := range items {
			if _, _, ok := isEIOPollingQuery(item); !ok {
				continue
			}
			p, _ := item["path"].(string)
			sd := byPath[p]
			if sd == nil {
				sd = &sideData{}
				byPath[p] = sd
			}
			sd.raw = append(sd.raw, item)
			parsed, ok := parseEIOCall(item)
			if !ok {
				sd.bad = true
				continue
			}
			sd.parsed = append(sd.parsed, parsed)
			if parsed.hasQuerySid {
				sd.qSids = append(sd.qSids, parsed.querySid)
			}
			if parsed.hasQueryT {
				sd.qTs = append(sd.qTs, parsed.queryT)
			}
			enc := ""
			if hdrs, ok := item["headers"].(map[string]any); ok {
				enc, _ = hdrs["content-encoding"].(string)
			}
			sd.encVals = append(sd.encVals, enc)
			for _, pkt := range parsed.packets {
				if pkt.keepalive {
					sd.kaCount++
				}
				if pkt.packetType == "open" && pkt.hasSid {
					sd.openSids = append(sd.openSids, pkt.rawSid)
				}
				if pkt.packetType == "connect" && pkt.hasSid && parsed.method == "GET" {
					sd.connSids = append(sd.connSids, pkt.rawSid)
				}
			}
		}
		return byPath
	}

	aByPath, cByPath := collect(a), collect(c)
	plans := map[string]*eioPathPlan{}
	for _, p := range sortedKeys(aByPath) {
		sa, sc := aByPath[p], cByPath[p]
		if sc == nil || sa.bad || sc.bad || len(sa.parsed) == 0 || len(sc.parsed) == 0 {
			continue
		}
		if slices.EqualFunc(sa.raw, sc.raw, identicalObject) {
			continue
		}
		plan := &eioPathPlan{
			stripKeepalives:   true,
			noisyQuerySid:     (len(sa.qSids) > 0 || len(sc.qSids) > 0) && (!slices.Equal(sa.qSids, sc.qSids) || len(sa.parsed) != len(sc.parsed)),
			noisyQueryT:       (len(sa.qTs) > 0 || len(sc.qTs) > 0) && (!slices.Equal(sa.qTs, sc.qTs) || len(sa.parsed) != len(sc.parsed)),
			noisyHandshakeSid: len(sa.openSids) > 0 && len(sc.openSids) > 0 && !slices.Equal(sa.openSids, sc.openSids),
			noisyConnectSid:   len(sa.connSids) > 0 && len(sc.connSids) > 0 && !slices.Equal(sa.connSids, sc.connSids),
			noisyEncoding:     !slices.Equal(sa.encVals, sc.encVals) && (hasNonEmpty(sa.encVals) || hasNonEmpty(sc.encVals)),
		}
		plans[p] = plan

		r.addNoise("responses: " + p + " realtime.polling")
		if plan.noisyQuerySid {
			r.addNoise("responses: " + p + " query.sid")
		}
		if plan.noisyQueryT {
			r.addNoise("responses: " + p + " query.t")
		}
		if plan.noisyHandshakeSid || plan.noisyConnectSid {
			r.addNoise("responses: " + p + " realtime.sid")
		}
		if sa.kaCount > 0 || sc.kaCount > 0 {
			r.addNoise("responses: " + p + " realtime.keepalive")
		}
	}
	return plans
}

func hasNonEmpty(vs []string) bool {
	for _, v := range vs {
		if v != "" {
			return true
		}
	}
	return false
}

func unpackEIOCall(item map[string]any, parsed parsedEIOCall, plan *eioPathPlan) ([]map[string]any, []responseMeta) {
	var items []map[string]any
	var metas []responseMeta

	var baseQuery map[string]any
	if len(parsed.extraQuery) > 0 {
		baseQuery = maps.Clone(parsed.extraQuery)
	}
	if !plan.noisyQuerySid && parsed.hasQuerySid {
		if baseQuery == nil {
			baseQuery = map[string]any{}
		}
		baseQuery["sid"] = parsed.querySid
	}
	if !plan.noisyQueryT && parsed.hasQueryT {
		if baseQuery == nil {
			baseQuery = map[string]any{}
		}
		baseQuery["t"] = parsed.queryT
	}

	var hdrs map[string]any
	if h, ok := item["headers"].(map[string]any); ok && len(h) > 0 {
		hdrs = maps.Clone(h)
		if plan.noisyEncoding {
			delete(hdrs, "content-encoding")
		}
		if len(hdrs) == 0 {
			hdrs = nil
		}
	}

	for _, pkt := range parsed.packets {
		if plan.stripKeepalives && pkt.keepalive {
			continue
		}
		out := map[string]any{
			"method":      parsed.method,
			"path":        parsed.path,
			"status":      200,
			"protocol":    "socketio",
			"eio":         parsed.eio,
			"namespace":   pkt.namespace,
			"packet_type": pkt.packetType,
		}
		if pkt.event != "" {
			out["event"] = pkt.event
		}
		if pkt.hasAckID {
			out["ack_id"] = pkt.ackID
		}
		if pkt.hasPayload {
			payload := pkt.payload
			if (pkt.packetType == "open" && plan.noisyHandshakeSid) || (pkt.packetType == "connect" && parsed.method == "GET" && plan.noisyConnectSid) {
				if obj, ok := payload.(map[string]any); ok {
					if sid, ok := obj["sid"].(string); ok && sid != "" {
						cloned := maps.Clone(obj)
						cloned["sid"] = noiseValue
						payload = cloned
					}
				}
			}
			out["payload"] = payload
		}
		if len(pkt.args) > 0 {
			out["args"] = pkt.args
		}
		if parsed.method == "POST" {
			out["response"] = "ok"
		}
		if len(baseQuery) > 0 {
			out["query"] = maps.Clone(baseQuery)
		}
		if len(hdrs) > 0 {
			out["headers"] = maps.Clone(hdrs)
		}
		meta := responseMeta{kind: respStrict, strictKey: true}
		if parsed.method == "GET" {
			meta = responseMeta{
				kind:       respRealtimeGET,
				bucket:     "rt:socketio:" + parsed.path,
				orderLabel: "GET " + parsed.path,
				strictKey:  true,
			}
		}
		items = append(items, out)
		metas = append(metas, meta)
	}
	return items, metas
}

func callContentType(item map[string]any, call *record.Call) string {
	if call != nil && call.Traffic != nil && call.Traffic.ResponseHeaders != nil {
		if ct := call.Traffic.ResponseHeaders.Get("Content-Type"); ct != "" {
			media, _, err := mime.ParseMediaType(ct)
			if err == nil {
				return strings.ToLower(media)
			}
			return strings.ToLower(strings.TrimSpace(ct))
		}
	}
	if hdrs, ok := item["headers"].(map[string]any); ok {
		if ct, ok := hdrs["content-type"].(string); ok && ct != "" {
			media, _, err := mime.ParseMediaType(ct)
			if err == nil {
				return strings.ToLower(media)
			}
			return strings.ToLower(strings.TrimSpace(ct))
		}
	}
	return ""
}

func parseSSECall(item map[string]any, call *record.Call) (parsedSSECall, bool) {
	status, ok := item["status"].(int)
	if !ok || status != 200 {
		return parsedSSECall{}, false
	}
	body, ok := item["response"].(string)
	if !ok || body == "" {
		return parsedSSECall{}, false
	}
	isEventStreamHeader := callContentType(item, call) == "text/event-stream"

	body = strings.TrimPrefix(body, "\uFEFF")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")

	lines := strings.Split(body, "\n")

	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var parsed parsedSSECall
	parsed.method, _ = item["method"].(string)
	parsed.path, _ = item["path"].(string)

	var (
		curEvent    string
		dataLines   []string
		hasData     bool
		curID       string
		curHasID    bool
		curRetry    string
		curHasRetry bool
		sawSSELine  bool
	)

	flushEvent := func() {
		if !hasData {
			curEvent = ""
			curID, curHasID = "", false
			curRetry, curHasRetry = "", false
			return
		}
		evName := curEvent
		if evName == "" {
			evName = "message"
		}
		rawData := strings.Join(dataLines, "\n")
		var dataVal any = rawData
		trimmed := strings.TrimSpace(rawData)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			if decoded, ok := decodeJSONValue(trimmed); ok {
				dataVal = decoded
			}
		}
		parsed.events = append(parsed.events, sseEvent{
			event:    evName,
			data:     dataVal,
			id:       curID,
			hasID:    curHasID,
			retry:    curRetry,
			hasRetry: curHasRetry,
		})
		curEvent = ""
		dataLines = nil
		hasData = false
		curID, curHasID = "", false
		curRetry, curHasRetry = "", false
	}

	for _, line := range lines {
		if line == "" {
			flushEvent()
			continue
		}
		if strings.HasPrefix(line, ":") {
			sawSSELine = true
			parsed.hasComments = true
			parsed.comments = append(parsed.comments, line)
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon {
			val = strings.TrimPrefix(val, " ")
		}
		switch field {
		case "data":
			sawSSELine = true
			hasData = true
			dataLines = append(dataLines, val)
		case "event":
			sawSSELine = true
			curEvent = val
		case "id":
			if strings.ContainsRune(val, '\x00') {
				return parsedSSECall{}, false
			}
			sawSSELine = true
			curID, curHasID = val, true
		case "retry":
			if val == "" || !allDigits(val) {
				return parsedSSECall{}, false
			}
			sawSSELine = true
			curRetry, curHasRetry = val, true
		default:
			return parsedSSECall{}, false
		}
	}

	if hasData {
		return parsedSSECall{}, false
	}
	if !sawSSELine {
		return parsedSSECall{}, false
	}

	if !isEventStreamHeader && len(parsed.events) == 0 {
		return parsedSSECall{}, false
	}
	return parsed, true
}

func (r *Report) detectSSEPlans(a, c []map[string]any, aApp, cApp []record.Call, eioPlans map[string]*eioPathPlan) map[string]*ssePathPlan {
	type sideData struct {
		raw         []map[string]any
		parsed      []parsedSSECall
		events      []sseEvent
		comments    []string
		hasComments bool
		bad         bool
	}
	collect := func(items []map[string]any, calls []record.Call) map[string]*sideData {
		byPath := map[string]*sideData{}
		for i, item := range items {
			p, _ := item["path"].(string)
			if eioPlans[p] != nil {
				continue
			}
			status, ok := item["status"].(int)
			if !ok || status != 200 {
				continue
			}
			var callPtr *record.Call
			if i < len(calls) {
				callPtr = &calls[i]
			}
			isSSEHeader := callContentType(item, callPtr) == "text/event-stream"
			parsed, ok := parseSSECall(item, callPtr)
			if !ok {
				if isSSEHeader {
					sd := byPath[p]
					if sd == nil {
						sd = &sideData{}
						byPath[p] = sd
					}
					sd.bad = true
				}
				continue
			}
			sd := byPath[p]
			if sd == nil {
				sd = &sideData{}
				byPath[p] = sd
			}
			sd.raw = append(sd.raw, item)
			sd.parsed = append(sd.parsed, parsed)
			sd.events = append(sd.events, parsed.events...)
			if parsed.hasComments {
				sd.hasComments = true
				sd.comments = append(sd.comments, parsed.comments...)
			}
		}
		return byPath
	}

	aByPath, cByPath := collect(a, aApp), collect(c, cApp)
	plans := map[string]*ssePathPlan{}
	for _, p := range sortedKeys(aByPath) {
		sa, sc := aByPath[p], cByPath[p]
		if sc == nil || sa.bad || sc.bad || len(sa.parsed) == 0 || len(sc.parsed) == 0 {
			continue
		}
		if slices.EqualFunc(sa.raw, sc.raw, identicalObject) {
			continue
		}
		idsDiffer := sseIDsDiffer(sa.events, sc.events)
		retriesDiffer := sseRetriesDiffer(sa.events, sc.events)
		commentsPresent := sa.hasComments || sc.hasComments
		commentsDiffer := !slices.Equal(sa.comments, sc.comments)
		framingDiffer := len(sa.parsed) != len(sc.parsed)

		plan := &ssePathPlan{
			stripComments: commentsPresent || commentsDiffer || framingDiffer || idsDiffer || retriesDiffer,
			stripID:       idsDiffer,
			stripRetry:    retriesDiffer,
		}
		plans[p] = plan

		r.addNoise("responses: " + p + " sse.stream")
		if commentsPresent {
			r.addNoise("responses: " + p + " sse.comments")
		}
		if plan.stripID {
			r.addNoise("responses: " + p + " sse.id")
		}
		if plan.stripRetry {
			r.addNoise("responses: " + p + " sse.retry")
		}
	}
	return plans
}

func sseIDsDiffer(a, c []sseEvent) bool {
	anyID := false
	for _, ev := range a {
		if ev.hasID {
			anyID = true
			break
		}
	}
	for _, ev := range c {
		if ev.hasID {
			anyID = true
			break
		}
	}
	if !anyID {
		return false
	}
	if len(a) != len(c) {
		return true
	}
	for i := range a {
		if a[i].hasID != c[i].hasID || a[i].id != c[i].id {
			return true
		}
	}
	return false
}

func sseRetriesDiffer(a, c []sseEvent) bool {
	anyRetry := false
	for _, ev := range a {
		if ev.hasRetry {
			anyRetry = true
			break
		}
	}
	for _, ev := range c {
		if ev.hasRetry {
			anyRetry = true
			break
		}
	}
	if !anyRetry {
		return false
	}
	if len(a) != len(c) {
		return true
	}
	for i := range a {
		if a[i].hasRetry != c[i].hasRetry || a[i].retry != c[i].retry {
			return true
		}
	}
	return false
}

func unpackSSECall(item map[string]any, parsed parsedSSECall, plan *ssePathPlan) ([]map[string]any, []responseMeta) {
	items := make([]map[string]any, 0, len(parsed.events))
	metas := make([]responseMeta, 0, len(parsed.events))
	for _, ev := range parsed.events {
		out := map[string]any{
			"method":   parsed.method,
			"path":     parsed.path,
			"status":   200,
			"protocol": "sse",
			"event":    ev.event,
			"data":     ev.data,
		}
		if !plan.stripID && ev.hasID {
			out["id"] = ev.id
		}
		if !plan.stripRetry && ev.hasRetry {
			out["retry"] = ev.retry
		}
		if q, ok := item["query"]; ok && q != nil {
			out["query"] = q
		}
		if h, ok := item["headers"]; ok && h != nil {
			out["headers"] = h
		}
		meta := responseMeta{kind: respStrict, strictKey: true}
		if parsed.method == "GET" {
			meta = responseMeta{
				kind:       respRealtimeGET,
				bucket:     "rt:sse:" + parsed.path,
				orderLabel: "GET " + parsed.path,
				strictKey:  true,
			}
		}
		items = append(items, out)
		metas = append(metas, meta)
	}
	return items, metas
}

var staticAssetExts = map[string]bool{
	".js": true, ".mjs": true, ".cjs": true, ".css": true,
	".svg": true, ".png": true, ".jpg": true, ".jpeg": true,
	".gif": true, ".webp": true, ".avif": true, ".ico": true, ".bmp": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".map": true, ".wasm": true, ".html": true, ".htm": true,
	".txt": true, ".xml": true, ".pdf": true,
	".mp3": true, ".mp4": true, ".webm": true, ".ogg": true, ".wav": true,
	".webmanifest": true,
}

var staticAssetPrefixes = []string{
	"/assets/", "/static/", "/public/", "/dist/", "/build/",
	"/_next/static/", "/fonts/", "/images/", "/img/", "/js/", "/css/", "/locales/",
}

func isStaticAsset(item map[string]any, call *record.Call) bool {
	method, _ := item["method"].(string)
	if method != "GET" && method != "HEAD" {
		return false
	}
	if _, isRT := item["protocol"]; isRT {
		return false
	}
	p, _ := item["path"].(string)
	lowerPath := strings.ToLower(p)
	ext := strings.ToLower(path.Ext(lowerPath))
	if staticAssetExts[ext] {
		return true
	}
	base := path.Base(lowerPath)
	if base == "manifest.json" || base == "favicon.ico" {
		return true
	}
	for _, prefix := range staticAssetPrefixes {
		if strings.HasPrefix(lowerPath, prefix) {
			return true
		}
	}
	ct := callContentType(item, call)
	switch {
	case ct == "application/javascript", ct == "text/javascript", ct == "text/css",
		ct == "application/wasm", ct == "text/html", ct == "application/manifest+json",
		strings.HasPrefix(ct, "image/"), strings.HasPrefix(ct, "font/"),
		strings.HasPrefix(ct, "application/font-"), strings.HasPrefix(ct, "audio/"),
		strings.HasPrefix(ct, "video/"):
		return true
	}
	if hdrs, ok := item["headers"].(map[string]any); ok {
		if cc, ok := hdrs["cache-control"].(string); ok && strings.Contains(strings.ToLower(cc), "immutable") {
			return true
		}
	}
	return false
}

func staticAssetBucket(method, p string) (bucket, label string) {
	dir := path.Dir(p)
	if dir == "." || dir == "/" {
		return "asset:" + method + ":file:" + p, method + " " + p
	}
	return "asset:" + method + ":dir:" + dir, method + " " + dir + "/*"
}

func transformResponses(items []map[string]any, calls []record.Call, eioPlans map[string]*eioPathPlan, ssePlans map[string]*ssePathPlan) ([]map[string]any, []responseMeta) {
	out := make([]map[string]any, 0, len(items))
	metas := make([]responseMeta, 0, len(items))
	for i, item := range items {
		var callPtr *record.Call
		if i < len(calls) {
			callPtr = &calls[i]
		}
		p, _ := item["path"].(string)

		if plan := eioPlans[p]; plan != nil {
			if parsed, ok := parseEIOCall(item); ok {
				unpacked, uMetas := unpackEIOCall(item, parsed, plan)
				out = append(out, unpacked...)
				metas = append(metas, uMetas...)
				continue
			}
		}

		if plan := ssePlans[p]; plan != nil {
			if parsed, ok := parseSSECall(item, callPtr); ok {
				unpacked, uMetas := unpackSSECall(item, parsed, plan)
				out = append(out, unpacked...)
				metas = append(metas, uMetas...)
				continue
			}
		}

		meta := responseMeta{kind: respStrict}
		if isStaticAsset(item, callPtr) {
			method, _ := item["method"].(string)
			bucket, label := staticAssetBucket(method, p)
			meta = responseMeta{kind: respStaticAsset, bucket: bucket, orderLabel: label}
		}
		out = append(out, item)
		metas = append(metas, meta)
	}
	return out, metas
}

func realtimeItemEntries(items []map[string]any) []*entry {
	out := make([]*entry, len(items))
	for i, item := range items {
		p, _ := item["path"].(string)
		if _, ok := item["protocol"].(string); ok {
			key := responseIdentity(item)
			out[i] = newEntry(key, key, item)
			out[i].shape = fmt.Sprint(item["status"])
			continue
		}
		group := fmt.Sprintf("%s #%d", ruleKey(item), strings.Count(p, "/"))
		out[i] = newEntry(ruleKey(item)+" "+p, group, item)
		out[i].shape = fmt.Sprint(item["status"])
	}
	markIds(out)
	return out
}

func responseIdentity(item map[string]any) string {
	base := callIdentity(item)
	proto, ok := item["protocol"].(string)
	if !ok {
		return base
	}
	parts := []string{base, proto}
	if ns, ok := item["namespace"].(string); ok && ns != "" {
		parts = append(parts, ns)
	}
	if pt, ok := item["packet_type"].(string); ok && pt != "" {
		parts = append(parts, pt)
	}
	if ev, ok := item["event"].(string); ok && ev != "" {
		parts = append(parts, ev)
	}
	return strings.Join(parts, " ")
}

func (r *Report) detectOrderInstability(
	ea, ec []*entry,
	aMeta []responseMeta,
	partner []int,
	ambiguous []bool,
	eioPlans map[string]*eioPathPlan,
	ssePlans map[string]*ssePathPlan,
) (unorderedBuckets, isolatedBuckets map[string]bool) {
	unorderedBuckets = map[string]bool{}
	isolatedBuckets = map[string]bool{}
	bucketLabel := map[string]string{}

	validPair := func(i int) bool {
		return partner[i] >= 0 && !ambiguous[i] && ea[i].shape == ec[partner[i]].shape
	}

	var paired []int
	for i := range ea {
		if aMeta[i].bucket != "" {
			bucketLabel[aMeta[i].bucket] = aMeta[i].orderLabel
		}
		if validPair(i) {
			paired = append(paired, i)
		}
	}

	for xIdx := 0; xIdx < len(paired); xIdx++ {
		i := paired[xIdx]
		pi := partner[i]
		mi := aMeta[i]
		for yIdx := xIdx + 1; yIdx < len(paired); yIdx++ {
			k := paired[yIdx]
			pk := partner[k]
			if pi <= pk {
				continue
			}

			mk := aMeta[k]
			if mi.kind == respStaticAsset {
				unorderedBuckets[mi.bucket] = true
			}
			if mk.kind == respStaticAsset {
				unorderedBuckets[mk.bucket] = true
			}
			if mi.kind == respRealtimeGET && mk.kind == respRealtimeGET && mi.bucket == mk.bucket {
				unorderedBuckets[mi.bucket] = true
			} else {
				if mi.kind == respRealtimeGET {
					isolatedBuckets[mi.bucket] = true
				}
				if mk.kind == respRealtimeGET {
					isolatedBuckets[mk.bucket] = true
				}
			}
		}
	}

	for _, p := range sortedKeys(eioPlans) {
		b := "rt:socketio:" + p
		if !unorderedBuckets[b] {
			isolatedBuckets[b] = true
			if bucketLabel[b] == "" {
				bucketLabel[b] = "GET " + p
			}
		}
	}
	for _, p := range sortedKeys(ssePlans) {
		b := "rt:sse:" + p
		if !unorderedBuckets[b] {
			isolatedBuckets[b] = true
			if bucketLabel[b] == "" {
				bucketLabel[b] = "GET " + p
			}
		}
	}

	for _, b := range sortedKeys(unorderedBuckets) {
		delete(isolatedBuckets, b)
		if lbl := bucketLabel[b]; lbl != "" {
			r.addNoise("responses: " + lbl + " (order)")
		}
	}
	for _, b := range sortedKeys(isolatedBuckets) {

		if strings.HasPrefix(b, "rt:") && bucketLabel[b] != "" {
			hasCrossInversion := false
			for xIdx := 0; xIdx < len(paired) && !hasCrossInversion; xIdx++ {
				i := paired[xIdx]
				for yIdx := xIdx + 1; yIdx < len(paired); yIdx++ {
					k := paired[yIdx]
					if partner[i] > partner[k] && (aMeta[i].bucket == b || aMeta[k].bucket == b) {
						hasCrossInversion = true
						break
					}
				}
			}
			if hasCrossInversion {
				r.addNoise("responses: " + bucketLabel[b] + " (stream order)")
			}
		}
	}

	return unorderedBuckets, isolatedBuckets
}

func (r *Report) comparePartitionedResponses(
	ea, eb []*entry,
	aMeta, bMeta []responseMeta,
	unorderedBuckets, isolatedBuckets map[string]bool,
) []ItemDiff {
	var mainA, mainB []*entry
	isoA := map[string][]*entry{}
	isoB := map[string][]*entry{}
	unA := map[string][]*entry{}
	unB := map[string][]*entry{}

	for i, e := range ea {
		b := aMeta[i].bucket
		switch {
		case b != "" && unorderedBuckets[b]:
			unA[b] = append(unA[b], e)
		case b != "" && isolatedBuckets[b]:
			isoA[b] = append(isoA[b], e)
		default:
			mainA = append(mainA, e)
		}
	}
	for j, e := range eb {
		b := bMeta[j].bucket
		switch {
		case b != "" && unorderedBuckets[b]:
			unB[b] = append(unB[b], e)
		case b != "" && isolatedBuckets[b]:
			isoB[b] = append(isoB[b], e)
		default:
			mainB = append(mainB, e)
		}
	}

	out := []ItemDiff{}
	out = append(out, r.compareEntrySlices("responses", mainA, mainB, responseIdentity)...)

	for _, b := range sortedKeys(isolatedBuckets) {
		if len(isoA[b]) == 0 && len(isoB[b]) == 0 {
			continue
		}
		out = append(out, r.compareEntrySlices("responses", isoA[b], isoB[b], responseIdentity)...)
	}

	for _, b := range sortedKeys(unorderedBuckets) {
		if len(unA[b]) == 0 && len(unB[b]) == 0 {
			continue
		}
		out = append(out, r.compareUnorderedEntries("responses", unA[b], unB[b], responseIdentity)...)
	}

	return out
}

func (r *Report) compareUnorderedEntries(section string, ea, eb []*entry, identity func(map[string]any) string) []ItemDiff {
	matchedA := make([]bool, len(ea))
	usedB := make([]bool, len(eb))
	index := newSameIndex(eb)

	for i, x := range ea {
		for _, j := range index.exact[x.canonical()] {
			if !usedB[j] {
				matchedA[i], usedB[j] = true, true
				r.matches = append(r.matches, match{x: x, y: eb[j], section: section})
				break
			}
		}
	}

	for i, x := range ea {
		if matchedA[i] {
			continue
		}
		for _, j := range index.of(x) {
			if !usedB[j] {
				matchedA[i], usedB[j] = true, true
				r.matches = append(r.matches, match{x: x, y: eb[j], section: section})
				break
			}
		}
	}

	var onlyA, onlyB []*entry
	for i, x := range ea {
		if !matchedA[i] {
			onlyA = append(onlyA, x)
		}
	}
	for j, y := range eb {
		if !usedB[j] {
			onlyB = append(onlyB, y)
		}
	}
	if len(onlyA) == 0 && len(onlyB) == 0 {
		return nil
	}

	shown := func(e, noiseFrom *entry) map[string]any {
		if noiseFrom == nil || len(noiseFrom.noise) == 0 {
			return e.value
		}
		return mask(e.value, "", noiseFrom.noise).(map[string]any)
	}

	out := []ItemDiff{}
	used := make([]bool, len(onlyB))
	byIdentity := map[string]map[string][]int{}
	for _, x := range onlyA {
		sig := noiseSignature(x.noise)
		ids, ok := byIdentity[sig]
		if !ok {
			ids = map[string][]int{}
			for j, y := range onlyB {
				id := identity(shown(y, x))
				ids[id] = append(ids[id], j)
			}
			byIdentity[sig] = ids
		}
		id := identity(shown(x, x))
		queue := ids[id]
		for len(queue) > 0 && used[queue[0]] {
			queue = queue[1:]
		}
		if len(queue) > 0 {
			j := queue[0]
			used[j] = true
			queue = queue[1:]
			y := onlyB[j]
			fields := reportedFields(x, y)
			out = append(out, ItemDiff{
				Change: "changed",
				A:      omitItem(shown(x, x), fields, "a"),
				B:      omitItem(shown(y, x), fields, "b"),
				Fields: fields,
			})
		} else {
			out = append(out, ItemDiff{Change: "only_in_a", A: shown(x, x)})
		}
		ids[id] = queue
	}
	for j, y := range onlyB {
		if !used[j] {
			out = append(out, ItemDiff{Change: "only_in_b", B: y.value})
		}
	}
	return out
}
