package reference

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var base = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

var scope = Scope{Game: "synthetic", Version: "v3", Character: "walker", Access: "ordinary"}

func TestNormalizeTopic(t *testing.T) {
	cases := map[string]struct {
		in, want string
		err      error
	}{
		"canonical":      {in: "POUR", want: "POUR"},
		"lower":          {in: "pour", want: "POUR"},
		"mixed":          {in: "Pour", want: "POUR"},
		"padded":         {in: "  pour\t", want: "POUR"},
		"digits":         {in: "level2", want: "LEVEL2"},
		"punctuation":    {in: "self-help_do'it", want: "SELF-HELP_DO'IT"},
		"longest":        {in: strings.Repeat("a", MaxTopicBytes), want: strings.Repeat("A", MaxTopicBytes)},
		"empty":          {in: "", err: ErrUnsafeTopic},
		"blank":          {in: "   ", err: ErrUnsafeTopic},
		"too long":       {in: strings.Repeat("a", MaxTopicBytes+1), err: ErrUnsafeTopic},
		"compound ;":     {in: "pour;fill", err: ErrUnsafeTopic},
		"compound ,":     {in: "pour,fill", err: ErrUnsafeTopic},
		"compound |":     {in: "pour|fill", err: ErrUnsafeTopic},
		"compound &":     {in: "pour&fill", err: ErrUnsafeTopic},
		"two words":      {in: "pour fill", err: ErrUnsafeTopic},
		"trailing space": {in: "pour ", want: "POUR"},
		"newline":        {in: "pour\nfill", err: ErrUnsafeTopic},
		"escape":         {in: "pour\x1b[2J", err: ErrUnsafeTopic},
		"nul":            {in: "pour\x00", err: ErrUnsafeTopic},
		"non-ascii":      {in: "caf\u00e9", err: ErrUnsafeTopic},
		"prefix ?":       {in: "?pour", err: ErrUnsafeTopic},
		"dot":            {in: "pour.fill", err: ErrUnsafeTopic},
		"slash":          {in: "pour/fill", err: ErrUnsafeTopic},
		"at":             {in: "@pour", err: ErrUnsafeTopic},
		"digit only":     {in: "123", want: "123"},
	}
	for name, tc := range cases {
		got, err := NormalizeTopic(tc.in)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("%s: NormalizeTopic(%q) error = %v, want %v", name, tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: NormalizeTopic(%q) = %q, %v; want %q, nil", name, tc.in, got, err, tc.want)
		}
	}
}

func TestInertText(t *testing.T) {
	cases := map[string]struct {
		in, want string
		err      error
	}{
		"plain":            {in: "Visible instructions.", want: "Visible instructions."},
		"utf8":             {in: "caf\u00e9 na\u00efve \u4e2d\u6587", want: "caf\u00e9 na\u00efve \u4e2d\u6587"},
		"nbsp":             {in: "a\u00a0b", want: "a\u00a0b"},
		"tab":              {in: "a\tb", want: "a\tb"},
		"crlf":             {in: "One.\r\nTwo.\r\n", want: "One.\nTwo.\n"},
		"lone cr":          {in: "One.\rTwo.", want: "One.\nTwo."},
		"csi":              {in: "\x1b[1;32mBold\x1b[0m plain", want: "Bold plain"},
		"osc bel":          {in: "\x1b]0;title\x07Body", want: "Body"},
		"osc st":           {in: "Body\x1b]0;title\x1b\\ tail", want: "Body tail"},
		"two byte esc":     {in: "\x1b7Save\x1b8Restore", want: "SaveRestore"},
		"blank":            {in: "", err: ErrInvalidEntry},
		"space only":       {in: " \n\t", err: ErrInvalidEntry},
		"esc only":         {in: "\x1b", err: ErrInvalidEntry},
		"unterminated":     {in: "\x1b[1", err: ErrInvalidEntry},
		"unterminated osc": {in: "prefix\x1b]0;title", err: ErrInvalidEntry},
		"unterminated csi": {in: "prefix\x1b[1;3", err: ErrInvalidEntry},
		"unterminated dcs": {in: "prefix\x1bPdata", err: ErrInvalidEntry},
		"dcs st":           {in: "prefix\x1bPdata\x1b\\suffix", want: "prefixsuffix"},
		"nul":              {in: "a\x00b", err: ErrInvalidEntry},
		"backspace":        {in: "a\bb", err: ErrInvalidEntry},
		"bell":             {in: "a\x07b", err: ErrInvalidEntry},
		"vertical tab":     {in: "a\x0bb", err: ErrInvalidEntry},
		"del":              {in: "a\x7fb", err: ErrInvalidEntry},
		"nel":              {in: "a\u0085b", err: ErrInvalidEntry},
		"c1 csi":           {in: "a\u009bb", err: ErrInvalidEntry},
		"bidi override":    {in: "a\u202eb", err: ErrInvalidEntry},
		"zero width":       {in: "a\u200bb", err: ErrInvalidEntry},
		"byte order mark":  {in: "\ufeffa", err: ErrInvalidEntry},
		"replacement":      {in: "a\ufffdb", err: ErrInvalidEntry},
		"noncharacter":     {in: "a\ufffeb", err: ErrInvalidEntry},
		"private use":      {in: "a\ue000b", err: ErrInvalidEntry},
		"invalid utf8":     {in: "a\xe2\x80b", err: ErrInvalidEntry},
		"too large":        {in: strings.Repeat("a", MaxTextBytes+1), err: ErrEntryTooLarge},
	}
	for name, tc := range cases {
		got, err := inertText(tc.in)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("%s: inertText(%q) error = %v, want %v", name, tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: inertText(%q) = %q, %v; want %q, nil", name, tc.in, got, err, tc.want)
		}
	}
}

func TestRememberRejectsInvalidInput(t *testing.T) {
	entry := func(mut func(*Entry)) Entry {
		e := Entry{Topic: "POUR", Text: "Pour it out.", Source: SourceHelp, At: base}
		if mut != nil {
			mut(&e)
		}
		return e
	}
	long := strings.Repeat("x", MaxScopeBytes+1)
	cases := map[string]struct {
		scope Scope
		entry Entry
		want  error
	}{
		"no game":      {Scope{Version: "v3", Character: "w", Access: "a"}, entry(nil), ErrInvalidScope},
		"no version":   {Scope{Game: "g", Character: "w", Access: "a"}, entry(nil), ErrInvalidScope},
		"no character": {Scope{Game: "g", Version: "v3", Access: "a"}, entry(nil), ErrInvalidScope},
		"no access":    {Scope{Game: "g", Version: "v3", Character: "w"}, entry(nil), ErrInvalidScope},
		"blank game":   {Scope{Game: "  ", Version: "v3", Character: "w", Access: "a"}, entry(nil), ErrInvalidScope},
		"long access":  {Scope{Game: "g", Version: "v3", Character: "w", Access: long}, entry(nil), ErrInvalidScope},
		"newline":      {Scope{Game: "g", Version: "v3\nx", Character: "w", Access: "a"}, entry(nil), ErrInvalidScope},
		"escape":       {Scope{Game: "g", Version: "v3", Character: "w", Access: "a\x1b[2J"}, entry(nil), ErrInvalidScope},
		"zero scope":   {Scope{}, entry(nil), ErrInvalidScope},

		"empty topic":  {scope, entry(func(e *Entry) { e.Topic = "" }), ErrUnsafeTopic},
		"compound":     {scope, entry(func(e *Entry) { e.Topic = "pour;fill" }), ErrUnsafeTopic},
		"long topic":   {scope, entry(func(e *Entry) { e.Topic = strings.Repeat("p", MaxTopicBytes+1) }), ErrUnsafeTopic},
		"escape topic": {scope, entry(func(e *Entry) { e.Topic = "pour\x1b" }), ErrUnsafeTopic},

		"no source":     {scope, entry(func(e *Entry) { e.Source = "" }), ErrUnsupportedSource},
		"memory":        {scope, entry(func(e *Entry) { e.Source = "memory" }), ErrUnsupportedSource},
		"map":           {scope, entry(func(e *Entry) { e.Source = "map" }), ErrUnsupportedSource},
		"grading":       {scope, entry(func(e *Entry) { e.Source = "answer-key" }), ErrUnsupportedSource},
		"source case":   {scope, entry(func(e *Entry) { e.Source = "Help" }), ErrUnsupportedSource},
		"source padded": {scope, entry(func(e *Entry) { e.Source = "help " }), ErrUnsupportedSource},

		"zero time":    {scope, entry(func(e *Entry) { e.At = time.Time{} }), ErrInvalidEntry},
		"blank text":   {scope, entry(func(e *Entry) { e.Text = " \n" }), ErrInvalidEntry},
		"control text": {scope, entry(func(e *Entry) { e.Text = "a\x00b" }), ErrInvalidEntry},
		"bidi text":    {scope, entry(func(e *Entry) { e.Text = "a\u202eb" }), ErrInvalidEntry},
		"huge text":    {scope, entry(func(e *Entry) { e.Text = strings.Repeat("a", MaxTextBytes+1) }), ErrEntryTooLarge},
	}
	for name, tc := range cases {
		l := New(time.Minute)
		err := l.Remember(tc.scope, tc.entry)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Remember error = %v, want %v", name, err, tc.want)
		}
		if l.Len() != 0 {
			t.Errorf("%s: rejected entry was stored (Len = %d)", name, l.Len())
		}
	}
}

func TestRememberStoresInertCopyAndTrims(t *testing.T) {
	l := New(time.Minute)
	e := Entry{Topic: "  pour ", Text: "\x1b[0mPour it out.\r\n", Source: SourceMessage, More: true, At: base}
	padded := Scope{Game: " synthetic ", Version: " v3", Character: "walker  ", Access: " ordinary"}
	if err := l.Remember(padded, e); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	got, ok := l.Lookup(scope, "POUR", base, allowAll)
	if !ok {
		t.Fatal("Lookup missed a scope that differs only by surrounding space")
	}
	want := Entry{Topic: "pour", Text: "Pour it out.\n", Source: SourceMessage, More: true, At: base}
	if got != want {
		t.Errorf("Lookup = %+v; want %+v", got, want)
	}
	for _, src := range []string{SourceHelp, SourceMessage, SourceManual} {
		l := New(time.Minute)
		if err := l.Remember(scope, Entry{Topic: "T" + src, Text: "x", Source: src, At: base}); err != nil {
			t.Errorf("Remember with source %q: %v", src, err)
		}
	}
}
