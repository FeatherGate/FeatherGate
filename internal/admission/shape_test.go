package admission

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

func TestScannerMatchesEncodingJSON(t *testing.T) {
	cases := [][]byte{[]byte("{}"), []byte("[]"), []byte(" \ntrue\t"), []byte("null"), []byte("123"), []byte("-0.12e+40"), []byte("1e99999"), []byte("\"\\ud800\""), []byte("\"\\ud800\\udc00\""), []byte("\"\\uDFFF\""), []byte("\"\\\"\\\\\\/\\b\\f\\n\\r\\t\""), []byte("{\"duplicate\":1,\"duplicate\":[{},null,true,\"x\"]}"), []byte(""), []byte(" "), []byte("01"), []byte("-.1"), []byte("1."), []byte("1e"), []byte("1e+"), []byte("+1"), []byte("[1,]"), []byte("{\"x\":1,}"), []byte("{\"x\" 1}"), []byte("[true false]"), []byte("{}{}"), []byte("trueX"), []byte("\"\\uQQQQ\""), []byte("\"\\u123\""), []byte("\"\\x20\""), []byte("\"unterminated"), {'"', 0xff, '"'}, {'"', 0, '"'}, {0xef, 0xbb, 0xbf, '{', '}'}, []byte(strings.Repeat("[", jsonMaxDepth) + "0" + strings.Repeat("]", jsonMaxDepth)), []byte(strings.Repeat("[", jsonMaxDepth+1) + "0" + strings.Repeat("]", jsonMaxDepth+1))}
	for i, raw := range cases {
		_, err := scanJSON(raw)
		if (err == nil) != json.Valid(raw) {
			t.Fatalf("syntax mismatch fixed case%d length%d", i, len(raw))
		}
	}
	rng := rand.New(rand.NewSource(4201))
	alphabet := []byte("{}[]:,\"\\0123456789-.eE+ \r\n\ttruefalsnulabcdef")
	for i := 0; i < 10000; i++ {
		raw := make([]byte, rng.Intn(128))
		for j := range raw {
			raw[j] = alphabet[rng.Intn(len(alphabet))]
		}
		_, err := scanJSON(raw)
		if (err == nil) != json.Valid(raw) {
			t.Fatalf("syntax mismatch random case%d length%d", i, len(raw))
		}
	}
}

func TestPotentialSerializationExpansion(t *testing.T) {
	cases := []struct {
		raw       []byte
		expansion int64
	}{
		{[]byte("\"<>&\""), 15},
		{[]byte("{\"<\":\"x\"}"), 5},
		{[]byte("\"\u2028\u2029\""), 6},
		{[]byte{'"', 0xff, 0xfe, '"'}, 4},
		{[]byte("\"\\u003c\\u2028\""), 0},
		{[]byte("\"\\\"\\\\\""), 0},
	}
	for i, tc := range cases {
		estimate, err := scanJSON(tc.raw)
		if err != nil || estimate.ExpansionBytes != tc.expansion {
			t.Fatalf("expansion mismatch case%d:got%d", i, estimate.ExpansionBytes)
		}
	}
}
