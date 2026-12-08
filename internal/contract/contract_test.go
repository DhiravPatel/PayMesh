package contract

import (
	"strings"
	"testing"
)

const sample = `
paths:
  /v1/things:
    get:
      parameters:
      - {in: query, name: limit, schema: {type: integer}}
      responses:
        '200':
          content:
            application/json:
              schema: {type: array, items: {$ref: '#/components/schemas/Thing'}}
    post:
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string, minLength: 1}
                at: {type: string, format: date-time}
      responses:
        '201':
          content:
            application/json:
              schema:
                allOf:
                - $ref: '#/components/schemas/Thing'
                - type: object
                  properties: {secret: {type: string}}
  /v1/things/{id}:
    delete:
      responses:
        '204': {description: gone}
components:
  schemas:
    Error: {type: object, required: [error], properties: {error: {type: object, additionalProperties: true}}}
    Thing:
      type: object
      required: [id, created_at]
      properties:
        id: {type: string, pattern: '^th_'}
        created_at: {type: string, format: date-time}
        day: {type: string, format: date}
        state: {type: string, enum: [on, off]}
        count: {type: [integer, 'null'], minimum: 1}
        nested: {type: object, properties: {a: {type: string}}}
        labels: {type: object, additionalProperties: {type: string}}
        either: {oneOf: [{type: string}, {type: integer}]}
`

func TestCheck(t *testing.T) {
	const at = `"created_at":"2026-12-01T10:00:00.000Z"`
	post := func(req, resp string) Exchange {
		return Exchange{Method: "POST", Target: "/v1/things", Request: []byte(req), Status: 201, ContentType: "application/json", Response: []byte(resp)}
	}
	get := func(target string, status int, resp string) Exchange {
		return Exchange{Method: "GET", Target: target, Status: status, ContentType: "application/json; charset=utf-8", Response: []byte(resp)}
	}
	for name, c := range map[string]struct {
		x    Exchange
		want string // a part of the only problem, "" for none
	}{
		"complete": {post(`{"name":"a","at":"2026-12-01T10:00:00+05:30"}`,
			`{"id":"th_1",`+at+`,"day":"2026-12-01","state":"on","count":null,"nested":{"a":"b"},"labels":{"x":"y"},"either":3,"secret":"s"}`), ""},
		"missing field":          {post(`{"name":"a"}`, `{"id":"th_1"}`), "created_at"},
		"unknown field":          {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"extra":1}`), "does not describe this field"},
		"unknown nested field":   {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"nested":{"b":1}}`), "nested.b"},
		"wrong type":             {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"secret":1}`), "secret"},
		"not an enum value":      {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"state":"broken"}`), "state"},
		"below the minimum":      {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"count":0}`), "count"},
		"null":                   {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"day":null}`), "day"},
		"pattern":                {post(`{"name":"a"}`, `{"id":"x_1",`+at+`}`), "^th_"},
		"time without ms":        {post(`{"name":"a"}`, `{"id":"th_1","created_at":"2026-12-01T10:00:00Z"}`), "created_at"},
		"not a day":              {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"day":"1 Dec"}`), "day"},
		"map value":              {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"labels":{"x":1}}`), "labels"},
		"no oneOf branch":        {post(`{"name":"a"}`, `{"id":"th_1",`+at+`,"either":true}`), "either"},
		"accepted unknown field": {post(`{"name":"a","colour":"red"}`, `{"id":"th_1",`+at+`}`), "request.colour"},
		"list":                   {get("/v1/things?limit=1", 200, `[{"id":"th_1",`+at+`}]`), ""},
		"unknown parameter":      {get("/v1/things?color=red", 200, `[]`), "color"},
		"refused parameter":      {get("/v1/things?color=red", 400, `{"error":{}}`), "does not list this status"},
		"shared refusal":         {get("/v1/things", 503, `{"error":{}}`), ""},
		"bad shared refusal":     {get("/v1/things", 503, `{}`), "error"},
		"unknown operation":      {get("/v1/nothing", 200, `{}`), "no such operation"},
		"unknown path, 404":      {get("/v1/nothing", 404, `{}`), ""},
		"a page":                 {get("/checkout", 200, `<html>`), ""},
		"no body":                {Exchange{Method: "DELETE", Target: "/v1/things/th_1", Status: 204}, ""},
		"undescribed body":       {Exchange{Method: "DELETE", Target: "/v1/things/th_1", Status: 204, Response: []byte("{}")}, "no body"},
	} {
		s, err := Parse([]byte(sample))
		if err != nil {
			t.Fatal(err)
		}
		got := s.Check(c.x)
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestUnknownKeywordsAreRefused(t *testing.T) {
	s, err := Parse([]byte(strings.Replace(sample, "minimum: 1", "multipleOf: 2", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Validate("Thing", []byte(`{"id":"th_1","created_at":"2026-12-01T10:00:00.000Z","count":3}`), true); len(got) != 1 || !strings.Contains(got[0], "multipleOf") {
		t.Fatalf("%q", got)
	}
}

func TestCheckEvent(t *testing.T) {
	if got := CheckEvent("no.such_event", []byte(`{}`)); len(got) != 1 || !strings.Contains(got[0], "no published schema") {
		t.Errorf("%q", got)
	}
	if got := CheckEvent("payment.succeeded", []byte(`{"type":"payment.succeeded","surprise":1}`)); len(got) < 2 {
		t.Errorf("a broken envelope passes: %q", got)
	}
}
