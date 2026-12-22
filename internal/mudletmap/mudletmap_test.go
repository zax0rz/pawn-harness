package mudletmap

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 1 Temple - 2 Road - 3 Road - 4 Bakery, a one-way drop 4 -> 1, a door to 5,
// a hidden exit to 6 and room 7 in another area.
const town = `<?xml version="1.0" encoding="UTF-8"?>
<map><areas><area id="1" name="Town"/><area id="2" name="Wild"/></areas><rooms>
<room id="1" area="1" title="Temple" environment="1"><coord x="0" y="0" z="0"/><exit direction="east" target="2"/></room>
<room id="2" area="1" title="Road"><exit direction="west" target="1"/><exit direction="east" target="3"/><exit direction="south" target="7"/></room>
<room id="3" area="1" title="Road"><exit direction="west" target="2"/><exit direction="north" target="4"/><exit direction="south" target="5" door="1"/><exit direction="up" target="6" hidden="1"/><exit direction="east" target="99"/></room>
<room id="4" area="1" title="Bakery"><exit direction="down" target="1"/></room>
<room id="5" area="1" title="Vault"/>
<room id="6" area="1" title="Secret"/>
<room id="7" area="2" title="Forest"><exit direction="north" target="2"/></room>
</rooms></map>`

func parse(t *testing.T, s string) *Map {
	t.Helper()
	m, err := Parse(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFrom(t *testing.T) {
	m := parse(t, town)
	if m.Rooms() != 7 {
		t.Fatalf("rooms = %d", m.Rooms())
	}
	for _, c := range []struct {
		name, here, home string
		want             View
	}{
		{"nearest of a repeated name, no doors, hidden exits or other areas", "1", "1", View{
			Exits:  []Exit{{"east", "Road"}},
			Places: []Place{{"Road", Route{1, "east"}}, {"Bakery", Route{3, "east"}}},
		}},
		{"one-way exits are not reversed", "4", "2", View{
			Exits:  []Exit{{"down", "Temple"}},
			Places: []Place{{"Temple", Route{1, "down"}}, {"Road", Route{2, "down"}}},
			Home:   &Route{2, "down"},
		}},
		{"home is found by number and across areas", "7", "3", View{
			Exits: []Exit{{"north", "Road"}},
			Home:  &Route{2, "north"},
		}},
		{"unreachable home", "1", "5", View{
			Exits:  []Exit{{"east", "Road"}},
			Places: []Place{{"Road", Route{1, "east"}}, {"Bakery", Route{3, "east"}}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := m.From(c.here, c.home)
			if !ok || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ok %v\n got %+v\nwant %+v", ok, got, c.want)
			}
		})
	}
	for _, here := range []string{"", "42", "opaque-key"} {
		if v, ok := m.From(here, "1"); ok {
			t.Errorf("From(%q) = %+v, want nothing", here, v)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for name, s := range map[string]string{
		"empty":     "",
		"not a map": "<html></html>",
		"cut short": town[:len(town)/2],
		"no rooms":  "<map><rooms/></map>",
		"twice":     `<map><rooms><room id="1"/><room id="1"/></rooms></map>`,
	} {
		if _, err := Parse(strings.NewReader(s)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCheckSource(t *testing.T) {
	for s, ok := range map[string]bool{
		"/tmp/map.xml": true, "https://example.org/map.xml": true, "http://127.0.0.1:8080/m.xml": true, "http://localhost/m.xml": true, "http://[::1]/m.xml": true,
		"map.xml": false, "http://example.org/map.xml": false, "file:///tmp/map.xml": false, "https://": false, "https://user:pw@example.org/m.xml": false, "": false,
	} {
		if err := CheckSource(s); (err == nil) != ok {
			t.Errorf("CheckSource(%q) = %v", s, err)
		}
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "map.xml")
	if err := os.WriteFile(path, []byte(town), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/map.xml":
			_, _ = w.Write([]byte(town))
		case "/away":
			http.Redirect(w, r, "http://example.org/map.xml", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, s := range []string{path, srv.URL + "/map.xml"} {
		if m, err := Load(context.Background(), s); err != nil || m.Rooms() != 7 {
			t.Errorf("Load(%q) = %v, %v", s, m, err)
		}
	}
	for _, s := range []string{path + ".missing", srv.URL + "/gone", srv.URL + "/away", "http://example.org/map.xml"} {
		if _, err := Load(context.Background(), s); err == nil {
			t.Errorf("Load(%q) succeeded", s)
		} else if strings.Contains(err.Error(), path) {
			t.Errorf("error shows the path: %v", err)
		}
	}
}
