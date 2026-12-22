// Package mudletmap reads the XML map format that Mudlet imports, which many
// MUDs publish for their players, and answers what a player would look up on
// it: what is next door, and which way to go for a named place.
package mudletmap

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	maxBytes    = 64 << 20
	loadTimeout = 20 * time.Second
)

type exit struct {
	direction string
	to        int
}

type room struct {
	title string
	area  int
	exits []exit
}

// Map is a parsed map. It is safe for concurrent use.
type Map struct{ rooms map[int]room }

// Rooms returns the number of rooms on the map.
func (m *Map) Rooms() int { return len(m.rooms) }

// CheckSource reports whether source is an absolute file path, an https URL or
// a loopback http URL. It reads nothing.
func CheckSource(source string) error {
	if filepath.IsAbs(source) {
		return nil
	}
	u, err := url.Parse(source)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return errors.New("map must be an absolute path, an https URL or a loopback http URL")
	}
	return checkURL(u)
}

func checkURL(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		return nil
	}
	return errors.New("map must be an absolute path, an https URL or a loopback http URL")
}

// Load reads and parses the map at source.
func Load(ctx context.Context, source string) (*Map, error) {
	if err := CheckSource(source); err != nil {
		return nil, err
	}
	if filepath.IsAbs(source) {
		f, err := os.Open(source)
		if err != nil {
			return nil, errors.New("map file could not be opened")
		}
		defer f.Close()
		return Parse(f)
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, errors.New("map URL is invalid")
	}
	client := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		return checkURL(r.URL)
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("map could not be downloaded")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("map download returned status %d", resp.StatusCode)
	}
	return Parse(resp.Body)
}

// Parse reads a Mudlet XML map. Exits the map marks as hidden are dropped.
// Exits with a door are dropped too, because a map cannot say whether a door is
// open.
func Parse(r io.Reader) (*Map, error) {
	var doc struct {
		XMLName xml.Name `xml:"map"`
		Rooms   []struct {
			ID    int    `xml:"id,attr"`
			Area  int    `xml:"area,attr"`
			Title string `xml:"title,attr"`
			Exits []struct {
				Direction string `xml:"direction,attr"`
				Target    int    `xml:"target,attr"`
				Door      string `xml:"door,attr"`
				Hidden    string `xml:"hidden,attr"`
			} `xml:"exit"`
		} `xml:"rooms>room"`
	}
	limited := &io.LimitedReader{R: r, N: maxBytes + 1}
	if err := xml.NewDecoder(limited).Decode(&doc); err != nil {
		if limited.N <= 0 {
			return nil, errors.New("map is too large")
		}
		return nil, errors.New("map is not a Mudlet XML map")
	}
	m := &Map{rooms: make(map[int]room, len(doc.Rooms))}
	for _, x := range doc.Rooms {
		if _, dup := m.rooms[x.ID]; dup {
			return nil, errors.New("map lists a room twice")
		}
		n := room{title: strings.TrimSpace(x.Title), area: x.Area}
		for _, e := range x.Exits {
			if e.Direction != "" && unset(e.Door) && unset(e.Hidden) {
				n.exits = append(n.exits, exit{e.Direction, e.Target})
			}
		}
		m.rooms[x.ID] = n
	}
	if len(m.rooms) == 0 {
		return nil, errors.New("map has no rooms")
	}
	return m, nil
}

func unset(flag string) bool { return flag == "" || flag == "0" }

// Exit is a neighbouring room by name.
type Exit struct{ Direction, Name string }

// Route is the length and first direction of a shortest walk.
type Route struct {
	Moves int    `json:"moves"`
	First string `json:"first"`
}

// Place is the nearest room with a given name.
type Place struct {
	Name string `json:"name"`
	Route
}

// View is the map as seen from one room. It carries no room numbers.
type View struct {
	Exits []Exit
	// Places are the other named rooms of the same area, nearest first.
	Places []Place
	// Home is the way to the home room, or nil when it is this room or no
	// walk is known.
	Home *Route
}

// From looks up the room with the given number. ok is false when the map does
// not have it, for example because the game did not say where the player is.
func (m *Map) From(here, home string) (v View, ok bool) {
	at, err := strconv.Atoi(here)
	if err != nil {
		return View{}, false
	}
	start, ok := m.rooms[at]
	if !ok {
		return View{}, false
	}
	for _, e := range start.exits {
		if to, known := m.rooms[e.to]; known {
			v.Exits = append(v.Exits, Exit{e.direction, to.title})
		}
	}
	// A route that stays in the area is preferred for places, so walk the area
	// for those and the whole map for home.
	named := map[string]bool{start.title: true, "": true}
	m.walk(at, func(r room) bool { return r.area == start.area }, func(id int, route Route) bool {
		if name := m.rooms[id].title; !named[name] {
			named[name] = true
			v.Places = append(v.Places, Place{name, route})
		}
		return true
	})
	if target, err := strconv.Atoi(home); err == nil && target != at {
		m.walk(at, func(room) bool { return true }, func(id int, route Route) bool {
			if id == target {
				v.Home = &route
			}
			return v.Home == nil
		})
	}
	return v, true
}

// walk visits rooms breadth first until visit returns false.
func (m *Map) walk(from int, enter func(room) bool, visit func(int, Route) bool) {
	type step struct {
		id    int
		route Route
	}
	seen := map[int]bool{from: true}
	for queue := []step{{id: from}}; len(queue) > 0; queue = queue[1:] {
		cur := queue[0]
		if cur.id != from && !visit(cur.id, cur.route) {
			return
		}
		for _, e := range m.rooms[cur.id].exits {
			to, ok := m.rooms[e.to]
			if !ok || seen[e.to] || !enter(to) {
				continue
			}
			seen[e.to] = true
			next := Route{Moves: cur.route.Moves + 1, First: cur.route.First}
			if cur.id == from {
				next.First = e.direction
			}
			queue = append(queue, step{e.to, next})
		}
	}
}
