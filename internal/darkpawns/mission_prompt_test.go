package darkpawns

import "testing"

func TestSkinAcrossAmbientPrompt(t *testing.T) {
	const prefix = "A beggar asks for your loose change.\r\n22H 100M 75V > "
	for _, tc := range []struct{ input, want string }{
		{prefix + "It is empty.\r\n22H 100M 75V > ", "empty"},
		{prefix + "It's full of a crystal clear liquid.", "full"},
		{prefix + "It is empty.\nIt's full of a crystal clear liquid.", ""},
		{prefix + "It is empty.\nIt is empty.", ""},
		{prefix + "A beggar says, 'It is empty.'", ""},
		{"22H says > It is empty.", ""},
		{prefix + "It's more than half full of a crystal clear liquid.\nIt is empty.", ""},
	} {
		got, err := parseSkinState(tc.input)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%q got %q err=%v", tc.input, got, err)
		}
	}
}
