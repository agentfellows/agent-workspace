package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/apihttp"
)

// operation is one address of the API.
type operation struct {
	method, path string
	who          apihttp.Who
	id           string // the method's name in the SDKs
	about        string
	body         string // the type sent, "" for none
	status       int
	answer       string // the type of the answer, or one of the below, "" for none
	params       []param
	repeatable   bool // it takes an Idempotency-Key
}

const (
	text     = "text/plain"
	cast     = "application/x-asciicast"
	accepted = "accepted" // {"id", "status"}
)

type param struct{ name, basic, about string }

var (
	turnParam   = param{"turn", "integer", "Only this turn of a warm session, the first being 1"}
	followParam = param{"follow", "boolean", "Keep the answer open and send more as it comes, until the session is over"}
)

const (
	owner = apihttp.OwnerOnly
	any_  = apihttp.AnyApp
	its   = apihttp.SessionsApp
)

// operations are the whole API. A test compares them with what the services
// answer (apihttptest.Described).
var operations = []operation{
	{method: "POST", path: "/v1/manifests/validate", who: any_, id: "validateManifest", about: "Checks a manifest, and lists every problem at once.", body: "ValidateRequest", status: 200, answer: "ValidateResult"},
	{method: "POST", path: "/v1/sessions", who: any_, id: "createSession", about: "Starts a session, and answers at once, before it has run. A repeat with the same Idempotency-Key answers 200 with the session that the first one started.", body: "CreateSessionRequest", status: 201, answer: "Session", repeatable: true},
	{method: "GET", path: "/v1/sessions", who: any_, id: "listSessions", about: "Lists sessions, newest first.", status: 200, answer: "SessionList"},
	{method: "GET", path: "/v1/sessions/{id}", who: its, id: "getSession", about: "A session's current state.", status: 200, answer: "Session"},
	{method: "GET", path: "/v1/sessions/{id}/events", who: its, id: "listEvents", about: "A page of a session's record. With follow it is a stream of server-sent events, each with an Event as its data, which ends after the session's last one.", status: 200, answer: "EventPage", params: []param{
		{"after", "integer", "Only events with a greater seq"}, {"limit", "integer", "The most events in a page"}, turnParam, followParam}},
	{method: "GET", path: "/v1/sessions/{id}/output", who: its, id: "getOutput", about: "What the agent printed. It is the agent's own account, not evidence.", status: 200, answer: text, params: []param{turnParam, followParam}},
	{method: "GET", path: "/v1/sessions/{id}/recording", who: its, id: "getRecording", about: "A shared session's terminal, as an asciicast v2 file.", status: 200, answer: cast},
	{method: "POST", path: "/v1/sessions/{id}/turns", who: its, id: "createTurn", about: "Gives an idle warm session its next turn.", body: "CreateTurnRequest", status: 201, answer: "Session", repeatable: true},
	{method: "POST", path: "/v1/sessions/{id}/end", who: its, id: "endSession", about: "Ends an idle warm session.", status: 202, answer: accepted},
	{method: "POST", path: "/v1/sessions/{id}/revoke", who: its, id: "revokeSession", about: "Stops a session. It ends with outcome revoked.", status: 202, answer: accepted},
	{method: "POST", path: "/v1/sessions/{id}/join-tokens", who: its, id: "createJoinToken", about: "Makes a link that lets one person type in a shared session. It works once, within 15 minutes.", status: 201, answer: "ShareToken"},
	{method: "POST", path: "/v1/sessions/{id}/observer-tokens", who: its, id: "createObserverToken", about: "Makes a link to watch a shared session, which works for an hour.", status: 201, answer: "ShareToken"},
	{method: "GET", path: "/v1/workspaces", who: any_, id: "listWorkspaces", about: "Lists the named workspaces.", status: 200, answer: "WorkspaceList"},
	{method: "DELETE", path: "/v1/workspaces/{name}", who: any_, id: "deleteWorkspace", about: "Deletes a named workspace and its files for good. One that a session holds, an idle warm one included, is refused with conflict.", status: 204, params: []param{
		{"app", "string", "With the owner's key: the application whose workspace it is. Without it, the owner's own"}}},
	{method: "GET", path: "/v1/upstreams", who: any_, id: "listUpstreams", about: "Lists the upstream profiles that a session may name.", status: 200, answer: "UpstreamList"},
	{method: "GET", path: "/v1/usage", who: any_, id: "getUsage", about: "Adds up what sessions used: an application's own, or with the owner's key everyone's.", status: 200, answer: "UsageReport", params: []param{
		{"from", "string", "The first day, in UTC, such as 2026-12-01. Without it, the first of this month"}, {"to", "string", "The day after the last"},
		{"group_by", "string", "day, model, app, or a label as label:NAME"}}},
	{method: "GET", path: "/v1/capacity", who: any_, id: "getCapacity", about: "How much room there is.", status: 200, answer: "Capacity"},
	{method: "PUT", path: "/v1/capacity", who: owner, id: "setCapacity", about: "Has the service take no new sessions, or take them again.", body: "SetCapacityRequest", status: 200, answer: "Capacity"},
	{method: "POST", path: "/v1/apps", who: owner, id: "createApp", about: "Adds an application, and answers with its first key.", body: "CreateAppRequest", status: 201, answer: "NewApp"},
	{method: "GET", path: "/v1/apps", who: owner, id: "listApps", about: "Lists the applications, by name.", status: 200, answer: "AppList"},
	{method: "PATCH", path: "/v1/apps/{name}", who: owner, id: "changeApp", about: "Changes what is set in the request.", body: "ChangeAppRequest", status: 200, answer: "App"},
	{method: "DELETE", path: "/v1/apps/{name}", who: owner, id: "removeApp", about: "Removes an application: its keys stop working, and its sessions end as revoked. Their record stays.", status: 204},
	{method: "POST", path: "/v1/apps/{name}/keys", who: owner, id: "createAppKey", about: "Gives an application a second key, to replace the first with.", status: 201, answer: "NewAppKey"},
	{method: "DELETE", path: "/v1/apps/{name}/keys/{number}", who: owner, id: "dropAppKey", about: "Has a key stop working.", status: 204},
	{method: "POST", path: "/v1/fleet/join-codes", who: owner, id: "createJoinCode", about: "Makes a code with which one machine can join the fleet.", status: 201, answer: "JoinCode"},
	{method: "GET", path: "/v1/fleet/workers", who: owner, id: "listWorkers", about: "Lists the fleet's machines.", status: 200, answer: "WorkerList"},
	{method: "PUT", path: "/v1/fleet/workers/{name}", who: owner, id: "setWorker", about: "Has the server give a worker no new sessions, or give it some again.", body: "SetWorkerRequest", status: 204},
	{method: "DELETE", path: "/v1/fleet/workers/{name}", who: owner, id: "removeWorker", about: "Takes a worker out of the fleet at once.", status: 204},
}

// object is a JSON object that keeps its order.
type object []member

type member struct {
	name  string
	value any
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		v, err := plain(m.value)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "%q:%s", m.name, v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// plain is v as JSON that leaves < and > as they are.
func plain(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

func ref(name string) object { return object{{"$ref", "#/components/schemas/" + name}} }

func openAPI(t *types) (string, error) {
	var paths object
	for _, op := range operations {
		if len(paths) == 0 || paths[len(paths)-1].name != op.path {
			paths = append(paths, member{op.path, object(nil)})
		}
		last := &paths[len(paths)-1]
		last.value = append(last.value.(object), member{strings.ToLower(op.method), op.describe()})
	}
	paths = append(paths, member{"/v1/health", object{{"get", object{{"operationId", "getHealth"}, {"summary", "Whether the service is up. It needs no key."},
		{"security", []any{}}, {"responses", object{{"200", answer("It is up", object{{"type", "object"}, {"required", []string{"ok"}}, {"properties", object{{"ok", object{{"type", "boolean"}}}}}})}}}}}}})

	var schemas object
	for _, s := range t.structs {
		schemas = append(schemas, member{s.name, t.schema(s)})
	}
	doc := object{
		{"openapi", "3.1.0"},
		{"info", object{{"title", "Agent Workspace"}, {"version", "1"}, {"license", object{{"name", "Apache-2.0"}, {"identifier", "Apache-2.0"}}},
			{"description", "Runs AI coding agents in sandboxes under an owner's rules. How it works: docs/service-api.md. This file is made by `make api`."}}},
		{"servers", []object{{{"url", "http://127.0.0.1:7171"}}}},
		{"security", []object{{{"key", []string{}}}}},
		{"paths", paths},
		{"webhooks", object{{"session", object{{"post", object{{"operationId", "receiveWebhook"},
			{"summary", "What an application's own address is told, signed as https://www.standardwebhooks.com says."},
			{"requestBody", content(ref("WebhookMessage"))},
			{"responses", object{{"2XX", object{{"description", "The message arrived. Any other answer has it sent again later"}}}}}}}}}}},
		{"components", object{
			{"securitySchemes", object{{"key", object{{"type", "http"}, {"scheme", "bearer"}, {"description", "The owner's key, or an application's"}}}}},
			{"schemas", schemas}}},
	}
	raw, err := plain(doc)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return "", err
	}
	return out.String() + "\n", nil
}

var inPath = regexp.MustCompile(`\{(\w+)\}`)

func (op operation) describe() object {
	who := map[apihttp.Who]string{owner: "the owner", any_: "the owner and every application", its: "the owner and the session's application"}[op.who]
	out := object{{"operationId", op.id}, {"summary", op.about}, {"x-called-by", who}}
	var params []object
	for _, m := range inPath.FindAllStringSubmatch(op.path, -1) {
		typ := "string"
		if m[1] == "number" {
			typ = "integer"
		}
		params = append(params, object{{"name", m[1]}, {"in", "path"}, {"required", true}, {"schema", object{{"type", typ}}}})
	}
	for _, p := range op.params {
		params = append(params, object{{"name", p.name}, {"in", "query"}, {"description", p.about}, {"schema", object{{"type", p.basic}}}})
	}
	if op.repeatable {
		params = append(params, object{{"name", "Idempotency-Key"}, {"in", "header"}, {"description", "Makes the request safe to repeat: 1 to 255 printable ASCII characters"}, {"schema", object{{"type", "string"}}}})
	}
	if params != nil {
		out = append(out, member{"parameters", params})
	}
	if op.body != "" {
		out = append(out, member{"requestBody", append(object{{"required", true}}, content(ref(op.body))...)})
	}
	var ok object
	switch op.answer {
	case "":
		ok = object{{"description", http.StatusText(op.status)}}
	case text, cast:
		ok = object{{"description", http.StatusText(op.status)}, {"content", object{{op.answer, object{{"schema", object{{"type", "string"}}}}}}}}
	case accepted:
		str := object{{"type", "string"}}
		ok = answer("It was asked to. It takes a moment", object{{"type", "object"}, {"required", []string{"id", "status"}}, {"properties", object{{"id", str}, {"status", str}}}})
	default:
		ok = answer(http.StatusText(op.status), ref(op.answer))
	}
	responses := object{{fmt.Sprint(op.status), ok}}
	if op.repeatable {
		responses = append(object{{"200", answer("The session that an earlier request with this key started", ref(op.answer))}}, responses...)
	}
	responses = append(responses, member{"default", answer("It was refused, or it failed", ref("ErrorBody"))})
	return append(out, member{"responses", responses})
}

func content(schema object) object {
	return object{{"content", object{{"application/json", object{{"schema", schema}}}}}}
}

func answer(about string, schema object) object {
	return append(object{{"description", about}}, content(schema)...)
}

func (t *types) schema(s structType) object {
	fields := t.allFields(s)
	return append(object{{"description", s.doc}}, objectOf(fields)...)
}

// allFields are a struct's own and those of what it embeds.
func (t *types) allFields(s structType) (out []field) {
	for _, e := range s.embeds {
		for _, other := range t.structs {
			if other.name == e {
				out = append(out, t.allFields(other)...)
			}
		}
	}
	return append(out, s.fields...)
}

func objectOf(fields []field) object {
	var required []string
	var props object
	for _, f := range fields {
		if !f.optional {
			required = append(required, f.name)
		}
		p := f.kind.schema()
		if f.doc != "" {
			p = append(object{{"description", f.doc}}, p...)
		}
		props = append(props, member{f.name, p})
	}
	out := object{{"type", "object"}}
	if required != nil {
		out = append(out, member{"required", required})
	}
	return append(out, member{"properties", props})
}

func (k kind) schema() object {
	switch {
	case k.ref != "":
		return ref(k.ref)
	case k.list != nil:
		return object{{"type", "array"}, {"items", k.list.schema()}}
	case k.object != nil:
		return objectOf(k.object)
	}
	switch k.basic {
	case "time":
		return object{{"type", "string"}, {"format", "date-time"}}
	case "labels":
		return object{{"type", "object"}, {"additionalProperties", object{{"type", "string"}}}}
	case "any":
		return object(nil)
	}
	return object{{"type", k.basic}}
}
