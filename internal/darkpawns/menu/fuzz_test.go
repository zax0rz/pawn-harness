package menu_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

func FuzzFromRow(f *testing.F) {
	seeds := []string{
		`{"seq":1,"prompt_received":true,"command":"look","text":"Hall","state":{"connected":true,"gmcp_enabled":true}}`,
		`{"seq":2,"prompt_received":true,"command":"look","text":"Hall","state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":50,"maxhp":100,"mp":20,"maxmp":20,"mv":30,"maxmv":50}},"progression":{"known":true,"fresh":true,"seq":2,"value":{"exp":10,"tnl":990,"position":"standing","fighting":false}},"combat":{"known":true,"fresh":true,"seq":2,"value":{"fighting":false}},"room":{"known":true,"fresh":true,"seq":2,"value":{"num":101,"name":"Hall","exits":{"n":102}}},"doors":{"known":true,"fresh":true,"seq":2,"value":{"num":101,"doors":{"n":{"name":"gate","state":"closed"}}}},"entities":{"known":true,"fresh":true,"seq":2,"value":{"num":101,"players":[{"name":"Bram","position":"standing","fighting":false}],"mobs":[{"name":"a beetle","target":"beetle","fighting":false}],"items":[{"name":"a basin","target":"basin"}]}},"skills":{"known":true,"fresh":true,"seq":2,"value":{"practices":0,"kind":"skill","skills":[{"name":"kick","proficiency":"good"},{"name":"bash","proficiency":"not learned"}]}},"inventory":{"known":true,"fresh":true,"seq":2,"value":[{"name":"a rye biscuit","vnum":901}]},"equipment":{"known":true,"fresh":true,"seq":2,"value":{"wield":{"name":"a mace","vnum":902}}}}}`,
		`{"seq":3,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":0,"doors":{}}}}}`,
		`{"seq":4,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":-1,"kind":"","skills":null}}}}`,
		`{"seq":5,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"inventory":{"known":true,"fresh":true,"value":[{"name":"a sword; rm -rf /\nquit","vnum":55555}]}}}`,
		`{}`,
		`[]`,
		`not json`,
		``,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, row []byte) {
		m, err := menu.FromRow(row)
		if err != nil {
			if !errors.Is(err, menu.ErrInvalidRow) {
				t.Fatalf("unexpected error type: %v", err)
			}
			// Error messages must stay static and never echo raw digits/tokens.
			for i := 0; i < len(err.Error()); i++ {
				b := err.Error()[i]
				if b >= '0' && b <= '9' {
					t.Fatalf("digit leaked in error %q", err.Error())
				}
			}
			return
		}
		for _, opt := range m.Options {
			if opt.Attack && opt.TargetKind == options.TargetPlayer {
				t.Fatalf("attack targeting player: %+v", opt)
			}
			for _, field := range []string{opt.Command, opt.Description, opt.Source, opt.Verb, opt.Target} {
				for i := 0; i < len(field); i++ {
					b := field[i]
					if b < 0x20 || b > 0x7e {
						t.Fatalf("non-printable byte 0x%02x in option %+v", b, opt)
					}
				}
				if strings.ContainsAny(field, ";|&$`") {
					t.Fatalf("shell metacharacter in option %+v", opt)
				}
			}
		}
	})
}
