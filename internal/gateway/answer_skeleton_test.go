package gateway

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func skeletonOf(in []byte, chunk int) []byte {
	var s answerSkeleton
	var out []byte
	for len(in) > 0 {
		n := min(chunk, len(in))
		out = s.reduce(out, in[:n])
		in = in[n:]
	}
	return out
}

// reducedValue is what the skeleton of a decoded value must decode to.
func reducedValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, item := range v {
			out[k] = reducedValue(item)
		}
		return out
	case []any:
		out := []any{}
		for i, item := range v {
			if _, number := item.(json.Number); number && i >= answerSkeletonNumbers {
				continue
			}
			out = append(out, reducedValue(item))
		}
		return out
	}
	return v
}

func skeletonDecode(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, json.Unmarshal(raw, &v)
	}
	return v, nil
}

// Short answers pass byte for byte; long ones keep every key, every
// container, every short value and the first elements of every array, and
// lose only number elements past the first ones and the tails of long
// strings, however the bytes are split across writes.
func TestAnswerSkeletonKeepsStructure(t *testing.T) {
	long := strings.Repeat("a", 5000)
	escaped := strings.Repeat(`é\n\"`, 2000)
	vector := strings.TrimSuffix(strings.Repeat("-0.25e-3, 7,\n1.5,", 4000), ",")
	for name, in := range map[string]string{
		"short":          `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":9}}`,
		"long text":      `{"usage":{"prompt_tokens":9},"choices":[{"message":{"content":"` + long + `","role":"assistant"},"finish_reason":"stop"}]}`,
		"escaped text":   `{"content":[{"type":"text","text":"` + escaped + `"}],"usage":{"input_tokens":9,"output_tokens":4}}`,
		"vectors":        `{"data":[{"embedding":[` + vector + `],"index":0},{"embedding":[` + vector + `],"index":1}],"usage":{"prompt_tokens":9,"total_tokens":9}}`,
		"mixed array":    `[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,"s",18,{"a":[19]},20 , null,true,21]`,
		"long key":       `{"` + long + `":"` + long + `","k":1}`,
		"nested strings": `{"a":["` + long + `","` + long + `",{"b":"` + long + `"}],"c":"\\"}`,
		"top string":     `"` + long + `"`,
		"spaces":         "{ \"a\" : [ 1 , 2 ] ,\n\"b\" : \"x\" }",
	} {
		want, err := skeletonDecode([]byte(in))
		if err != nil {
			t.Fatal(name, err)
		}
		whole := skeletonOf([]byte(in), len(in))
		for _, chunk := range []int{1, 2, 3, 7, 1000} {
			if got := skeletonOf([]byte(in), chunk); !bytes.Equal(got, whole) {
				t.Fatalf("%s: writes of %d bytes give another skeleton", name, chunk)
			}
		}
		got, err := skeletonDecode(whole)
		if err != nil {
			t.Fatalf("%s: skeleton does not decode: %v: %.200s", name, err, whole)
		}
		if len(in) < answerSkeletonString && name != "mixed array" && string(whole) != in {
			t.Fatalf("%s: short answer changed: %s", name, whole)
		}
		if len(in) > 4*answerSkeletonString+1000 && len(whole) > len(in)/2 && name != "long key" {
			t.Fatalf("%s: %d bytes reduced only to %d", name, len(in), len(whole))
		}
		// Compare shapes: a long string keeps a prefix of itself.
		var same func(a, b any) bool
		same = func(a, b any) bool {
			switch a := a.(type) {
			case map[string]any:
				b, ok := b.(map[string]any)
				if !ok || len(a) != len(b) {
					return false
				}
				for k := range a {
					if !same(a[k], b[k]) {
						return false
					}
				}
				return true
			case []any:
				b, ok := b.([]any)
				if !ok || len(a) != len(b) {
					return false
				}
				for i := range a {
					if !same(a[i], b[i]) {
						return false
					}
				}
				return true
			case string:
				b, ok := b.(string)
				if !ok {
					return false
				}
				if len(a) <= answerSkeletonString/6 {
					return a == b
				}
				return b != "" && strings.HasPrefix(a, strings.TrimRight(b, "�"))
			}
			return reflect.DeepEqual(a, b)
		}
		if !same(reducedValue(want), got) {
			t.Fatalf("%s: skeleton has another shape: %.300s", name, whole)
		}
	}
}

// An answer that does not decode never decodes once reduced: a cut answer,
// a control character or an invalid escape in a dropped string tail, a
// malformed number among dropped elements.
func TestAnswerSkeletonKeepsMalformedJSONMalformed(t *testing.T) {
	long := strings.Repeat("a", 3000)
	numbers := strings.Repeat("1,", 40)
	cases := []string{
		`{"a":"` + long,
		`{"a":"` + long + `"`,
		`{"a":"` + long + "\n" + `"}`,
		`{"a":"` + long + `\x"}`,
		`{"a":"` + long + `\u12"}`,
		`{"a":"` + long + `\u12zz"}`,
		`{"a":"` + long + `\"}`,
		`{"a":[` + numbers + `1.2.3,4]}`,
		`{"a":[` + numbers + `--5]}`,
		`{"a":[` + numbers + `01]}`,
		`{"a":[` + numbers + `1e]}`,
		`{"a":[` + numbers + `1,]}`,
		`{"a":[` + numbers + `,1]}`,
		`{"a":[` + numbers + `1 2]}`,
		`{"a":[` + numbers + `1`,
		`{"a":[` + numbers + `1}`,
		`{"a":[` + numbers + strings.Repeat("9", 200) + `x]}`,
		`{"a":[` + numbers + `-]}`,
		`{"a":"` + long + `"} trailing`,
	}
	// Every prefix of a valid long answer is a cut answer.
	valid := `{"data":[{"embedding":[` + numbers + `0.5],"text":"` + long + `é"}],"usage":{"prompt_tokens":9}}`
	r := rand.New(rand.NewSource(268))
	for i := 0; i < 400; i++ {
		cases = append(cases, valid[:1+r.Intn(len(valid)-1)])
	}
	// And a valid answer with one byte changed, when that breaks it.
	for i := 0; i < 2000; i++ {
		b := []byte(valid)
		b[r.Intn(len(b))] = []byte(`"\,:[]{}x0-. ` + "\x00\n")[r.Intn(15)]
		cases = append(cases, string(b))
	}
	for _, in := range cases {
		if json.Valid([]byte(in)) {
			continue
		}
		for _, chunk := range []int{1, 5, len(in)} {
			if out := skeletonOf([]byte(in), chunk); json.Valid(out) {
				t.Fatalf("malformed answer became valid:\n in: %.120s...%s\nout: %.300s", in, in[max(0, len(in)-60):], out)
			}
		}
	}
}

// Past the depth it follows, the rest is kept as it came.
func TestAnswerSkeletonDepthBound(t *testing.T) {
	in := strings.Repeat("[", answerSkeletonDepth+5) + `"` + strings.Repeat("a", 5000) + `"` + strings.Repeat("]", answerSkeletonDepth+5)
	if out := skeletonOf([]byte(in), 64); string(out) != in {
		t.Fatalf("deep answer changed: %d of %d bytes", len(out), len(in))
	}
}

func TestWellFormedNumber(t *testing.T) {
	for in, want := range map[string]bool{"0": true, "-0": true, "12": true, "-1.5e+10": true, "1E5": true, "0.25": true,
		"": false, "-": false, "01": false, "1.": false, ".5": false, "1e": false, "1e+": false, "+1": false, "1.2.3": false, "1x": false, "--1": false, "0x10": false} {
		if wellFormedNumber([]byte(in)) != want || want != (json.Valid([]byte(in)) && in != "") {
			t.Errorf("%q: got %v, want %v", in, wellFormedNumber([]byte(in)), want)
		}
	}
}
