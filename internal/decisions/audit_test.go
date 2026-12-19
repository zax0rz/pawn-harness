package decisions

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestScreenIdentity(t *testing.T) {
	cfg := Config{APIKey: "offline"}
	j, e := NewJev(cfg)
	if e != nil {
		t.Fatal(e)
	}
	o, e := NewOpenAI(cfg)
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.Open("testdata/choices.ndjson")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	n := 0
	for s.Scan() {
		var r Request
		if e := json.Unmarshal(s.Bytes(), &r); e != nil {
			t.Fatal(e)
		}
		b, e := j.BuildPayload(r)
		if e != nil {
			t.Fatal(e)
		}
		var jr struct {
			State     string
			Questions map[string]struct {
				Criteria     map[string]string
				Instructions string
			}
		}
		if json.Unmarshal(b, &jr) != nil || jr.State != r.Input || !reflect.DeepEqual(jr.Questions["action"].Criteria, r.Criteria) || jr.Questions["action"].Instructions != r.Instructions {
			t.Fatal("Jev mismatch")
		}
		b, e = o.BuildPayload(r)
		if e != nil {
			t.Fatal(e)
		}
		var or struct {
			Input     string
			Questions []struct {
				Choices      []struct{ Value, Description string }
				Instructions string
			}
		}
		if json.Unmarshal(b, &or) != nil || or.Input != r.Input || len(or.Questions) != 1 || or.Questions[0].Instructions != r.Instructions {
			t.Fatal("OpenAI mismatch")
		}
		m := map[string]string{}
		for _, c := range or.Questions[0].Choices {
			m[c.Value] = c.Description
		}
		if !reflect.DeepEqual(m, r.Criteria) {
			t.Fatal("menu changed")
		}
		n++
	}
	if n != 12 || s.Err() != nil {
		t.Fatal("incomplete screen")
	}
}

func TestLockedDestinations(t *testing.T) {
	for _, newAdapter := range []func(Config) (*Adapter, error){NewJev, NewOpenAI} {
		for _, cfg := range []Config{{APIKey: "offline", Endpoint: "https://example.invalid/"}, {APIKey: "offline", Model: "other"}} {
			if _, err := newAdapter(cfg); err == nil {
				t.Fatal("accepted unreviewed endpoint or model")
			}
		}
	}
}
