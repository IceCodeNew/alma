package jsonx

import (
	"math"
	"math/rand"
	"testing"
)

func TestEqual(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{`{"a":1,"b":null}`, `{"b":null,"a":1.0}`, true},
		{`{"depth":1}`, `{"depth":2}`, false},
		{`{"a":null}`, `{}`, false},
		{`[1,2]`, `[2,1]`, false},
		{`{`, `{`, true},
		{`{`, `[`, false},
	} {
		if got := Equal([]byte(tc.a), []byte(tc.b)); got != tc.want {
			t.Errorf("Equal(%s, %s) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestObjectOrderIsJS(t *testing.T) {
	v, err := Parse([]byte(`{"b":1,"10":2,"a":3,"2":4,"01":5}`))
	if err != nil {
		t.Fatal(err)
	}
	// Array-index keys first, ascending; then the rest in insertion order.
	if got, want := string(Marshal(v)), `{"2":4,"10":2,"b":1,"a":3,"01":5}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	o := v.(*Object)
	o.Set("b", "x") // keeps its place
	o.Delete("a")
	o.Set("a", nil) // goes to the end
	if got, want := string(Marshal(o)), `{"2":4,"10":2,"b":"x","01":5,"a":null}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestDuplicateKeysLastWinsFirstPosition(t *testing.T) {
	v, err := Parse([]byte(`{"a":1,"b":2,"a":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(Marshal(v)); got != `{"a":3,"b":2}` {
		t.Fatalf("got %s", got)
	}
}

func TestFormatNumber(t *testing.T) {
	for _, c := range []struct {
		f    float64
		want string
	}{
		{0, "0"}, {math.Copysign(0, -1), "0"}, {1, "1"}, {-1.5, "-1.5"}, {0.1, "0.1"},
		{1e21, "1e+21"}, {1e20, "100000000000000000000"}, {1e-7, "1e-7"}, {0.000001, "0.000001"},
		{123456789.125, "123456789.125"}, {1.5e300, "1.5e+300"}, {math.NaN(), "null"}, {math.Inf(1), "null"},
	} {
		if got := FormatNumber(c.f); got != c.want {
			t.Errorf("FormatNumber(%v) = %q, want %q", c.f, got, c.want)
		}
	}
}

func TestMarshalStringEscapes(t *testing.T) {
	// JSON.stringify leaves non-ASCII and </> alone, escapes controls.
	got := string(Marshal("é<>&\u2028\x01\"\\\n"))
	want := `"é<>&` + "\u2028" + `\u0001\"\\\n"`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestRoundTripKeepsNumbers(t *testing.T) {
	in := `{"n":[1,1.5,-0,12345678901234567890],"s":"x","t":true,"z":null,"o":{}}`
	v, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	// -0 prints as 0; big integers print the way JS prints the nearest double.
	want := `{"n":[1,1.5,0,12345678901234567000],"s":"x","t":true,"z":null,"o":{}}`
	if got := string(Marshal(v)); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestDeepCloneIsDeep(t *testing.T) {
	v, _ := Parse([]byte(`{"a":{"b":[1,{"c":2}]}}`))
	c := DeepClone(v).(*Object)
	c.Val("a").(*Object).Set("b", "gone")
	if got := string(Marshal(v)); got != `{"a":{"b":[1,{"c":2}]}}` {
		t.Fatalf("original changed: %s", got)
	}
}

func TestTruthyAndCoercions(t *testing.T) {
	for _, c := range []struct {
		v    any
		want bool
	}{{nil, false}, {false, false}, {0.0, false}, {math.NaN(), false}, {"", false}, {"0", true}, {NewObject(), true}, {[]any{}, true}} {
		if Truthy(c.v) != c.want {
			t.Errorf("Truthy(%#v) != %v", c.v, c.want)
		}
	}
	if !IsJSObject([]any{}) || !IsJSObject(NewObject()) || IsJSObject(nil) || IsJSObject("x") {
		t.Error("IsJSObject")
	}
	if ToNumber(" 12 ") != 12 || !math.IsNaN(ToNumber("x")) || ToNumber("") != 0 || ToNumber(true) != 1 || ToNumber(nil) != 0 {
		t.Error("ToNumber")
	}
	if TrimJS("\u00a0\ufeff x \u3000") != "x" {
		t.Error("TrimJS")
	}
}

func TestParseRejects(t *testing.T) {
	for _, s := range []string{``, `{`, `{"a":1}x`, `[1,]`, `{'a':1}`} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("Parse(%q) succeeded", s)
		}
	}
}

func TestMarshalIndent(t *testing.T) {
	v, err := Parse([]byte(`{"a":[1,{"b":[]},{}],"c":{"d":"x "},"e":null,"2":true}`))
	if err != nil {
		t.Fatal(err)
	}
	// JSON.stringify(JSON.parse(that), null, 2)
	want := "{\n  \"2\": true,\n  \"a\": [\n    1,\n    {\n      \"b\": []\n    },\n    {}\n  ],\n  \"c\": {\n    \"d\": \"x \"\n  },\n  \"e\": null\n}"
	if got := string(MarshalIndent(v, "  ")); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := string(MarshalIndent([]any{}, "  ")); got != "[]" {
		t.Fatalf("empty array: %q", got)
	}
}

// TestSmallIntIsFormatNumber: the whole-number way writes what the
// general one does.
func TestSmallIntIsFormatNumber(t *testing.T) {
	vals := []float64{0, math.Copysign(0, -1), 1, -1, 9, 10, 99, 100, 1e14, 1e15 - 1, -(1e15 - 1), 1765432109876, -2147483648}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		vals = append(vals, math.Trunc((r.Float64()*2-1)*math.Pow(10, float64(r.Intn(16)))))
	}
	for _, f := range vals {
		if _, ok := smallInt(f); !ok {
			t.Fatalf("%v not small", f)
		}
		if got, want := FormatNumber(f), formatNumber(f); got != want {
			t.Fatalf("%v: %s, want %s", f, got, want)
		}
		if got, want := MarshalString(f), formatNumber(f); got != want {
			t.Fatalf("%v: Marshal %s, want %s", f, got, want)
		}
	}
	for _, f := range []float64{1e15, -1e15, 0.5, 1e21, math.NaN(), math.Inf(1)} {
		if _, ok := smallInt(f); ok {
			t.Fatalf("%v small", f)
		}
	}
}
