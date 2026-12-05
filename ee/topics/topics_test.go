package topics

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// blobs draws groups of unit vectors around random unit centres, plus
// scattered points that belong to no group. truth holds each point's
// group, -1 for a scattered one.
func blobs(seed uint64, dims int, sizes []int, noise float64, scattered int) (vectors [][]float32, truth []int) {
	rng := rand.New(rand.NewPCG(seed, 7))
	unit := func() []float32 {
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(rng.NormFloat64())
		}
		Normalize(v)
		return v
	}
	for g, size := range sizes {
		centre := unit()
		for i := 0; i < size; i++ {
			v := make([]float32, dims)
			for j := range v {
				v[j] = centre[j] + float32(rng.NormFloat64()*noise)
			}
			Normalize(v)
			vectors, truth = append(vectors, v), append(truth, g)
		}
	}
	for i := 0; i < scattered; i++ {
		vectors, truth = append(vectors, unit()), append(truth, -1)
	}
	return vectors, truth
}

// purity is the share of assigned points whose cluster's majority group is
// their own, and the number of distinct majority groups.
func purity(res FitResult, truth []int) (share float64, groups int) {
	right, assigned := 0, 0
	seen := map[int]bool{}
	for _, c := range res.Clusters {
		counts := map[int]int{}
		for _, m := range c.Members {
			counts[truth[m]]++
		}
		major, n := -2, 0
		for g, k := range counts {
			if k > n || k == n && g < major {
				major, n = g, k
			}
		}
		seen[major] = true
		right += n
		assigned += len(c.Members)
	}
	if assigned == 0 {
		return 0, 0
	}
	return float64(right) / float64(assigned), len(seen)
}

func TestFitRecoversPlantedGroups(t *testing.T) {
	sizes := []int{47, 36, 31, 30, 24, 21, 35, 31, 30}
	for _, dims := range []int{48, 256, 1024} {
		vectors, truth := blobs(11, dims, sizes, 0.035*math.Sqrt(256/float64(dims)), 18)
		res := Fit(vectors, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: 42})
		share, groups := purity(res, truth)
		outliers := 0
		for i, c := range res.Assignment {
			if c < 0 {
				outliers++
				// A scattered point must not have been forced into a topic.
			} else if truth[i] == -1 {
				t.Errorf("dims %d: scattered point %d joined topic %d", dims, i, c)
			}
		}
		if len(res.Clusters) != len(sizes) || groups != len(sizes) || share < 0.99 {
			t.Fatalf("dims %d: %d clusters over %d groups, purity %.3f (k %d, silhouette %.3f)", dims, len(res.Clusters), groups, share, res.K, res.Silhouette)
		}
		if float64(outliers) > 0.15*float64(len(vectors)) || outliers < 18 {
			t.Fatalf("dims %d: %d outliers of %d", dims, outliers, len(vectors))
		}
		for i := 1; i < len(res.Clusters); i++ {
			if len(res.Clusters[i].Members) > len(res.Clusters[i-1].Members) {
				t.Fatal("clusters are not largest first")
			}
		}
		// Deterministic: the same input and seed give the same answer.
		again := Fit(vectors, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: 42})
		if !reflect.DeepEqual(res.Assignment, again.Assignment) || !reflect.DeepEqual(res.Clusters, again.Clusters) {
			t.Fatalf("dims %d: two fits of the same input differ", dims)
		}
	}
}

func TestFitSmallAndDegenerateCohorts(t *testing.T) {
	vectors, _ := blobs(3, 32, []int{9}, 0.05, 0)
	if res := Fit(vectors, FitOptions{MinMembers: 15}); len(res.Clusters) != 0 || res.Assignment[0] != -1 {
		t.Fatal("a cohort under the floor produced a topic")
	}
	if res := Fit(vectors, FitOptions{MinMembers: 3}); len(res.Clusters) < 1 {
		t.Fatal("small-sample mode produced no topic")
	}
	if res := Fit(nil, FitOptions{}); len(res.Clusters) != 0 || len(res.Assignment) != 0 {
		t.Fatal("empty cohort")
	}
	// One point repeated: one topic, every member inside the floor radius.
	same := make([][]float32, 40)
	for i := range same {
		same[i] = []float32{0.6, 0.8, 0, 0}
	}
	res := Fit(same, FitOptions{MinMembers: 15})
	if len(res.Clusters) != 1 || len(res.Clusters[0].Members) != 40 || res.Clusters[0].Radius < minRadius {
		t.Fatalf("identical points: %d clusters", len(res.Clusters))
	}
	// Two groups, one under the floor: it dissolves into outliers.
	vectors, truth := blobs(5, 64, []int{40, 6}, 0.03, 0)
	res = Fit(vectors, FitOptions{MinMembers: 15})
	if len(res.Clusters) != 1 {
		t.Fatalf("%d clusters, want the large group alone", len(res.Clusters))
	}
	for i, c := range res.Assignment {
		if truth[i] == 1 && c != -1 {
			t.Fatal("a member of the dissolved group was kept in the other topic")
		}
	}
}

func TestFitSplitsAClusterThatIsTwoGroups(t *testing.T) {
	// Many equal groups and strays: whatever the seeds of k-means did, the
	// fit ends with one topic per group, at several seeds.
	sizes := make([]int, 40)
	for i := range sizes {
		sizes[i] = 50
	}
	vectors, truth := blobs(8, 256, sizes, 0.02, 40)
	for _, seed := range []uint64{1, 7, 42, 99} {
		res := Fit(vectors, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: seed})
		if share, groups := purity(res, truth); len(res.Clusters) != len(sizes) || groups != len(sizes) || share < 0.999 {
			t.Fatalf("seed %d: %d topics over %d groups, purity %.3f", seed, len(res.Clusters), groups, share)
		}
	}
	// One blob is not split.
	one, _ := blobs(8, 256, []int{400}, 0.05, 0)
	if res := Fit(one, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: 42}); len(res.Clusters) > 2 {
		t.Fatal("one group became", len(res.Clusters), "topics")
	}
}

func TestFitRefusesAGroupOfUnrelatedPoints(t *testing.T) {
	// Forty planted groups and four hundred points that are near nothing,
	// in a space wide enough that k-means gathers the strays into groups
	// of their own: none of those is a topic.
	sizes := make([]int, 12)
	for i := range sizes {
		sizes[i] = 60
	}
	vectors, truth := blobs(4, 512, sizes, 0.012, 300)
	res := Fit(vectors, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: 42})
	if len(res.Clusters) != len(sizes) {
		t.Fatalf("%d topics for %d groups", len(res.Clusters), len(sizes))
	}
	for i, c := range res.Assignment {
		if truth[i] == -1 && c != -1 {
			t.Fatal("an unrelated point is in a topic")
		}
	}
	for _, c := range res.Clusters {
		if c.Radius > maxSpread*radiusSlack {
			t.Fatal("a topic wider than the bound", c.Radius)
		}
	}
}

func TestServingRuleAndRadius(t *testing.T) {
	vectors, _ := blobs(9, 64, []int{60, 60}, 0.04, 0)
	res := Fit(vectors, FitOptions{MinMembers: 15})
	if len(res.Clusters) != 2 {
		t.Fatalf("%d clusters", len(res.Clusters))
	}
	c0 := res.Clusters[0]
	// A centroid is inside its own topic; its opposite is in none.
	if i, d, runner := Nearest(c0.Centroid, res.Clusters); i != 0 || d > 1e-5 || runner <= d {
		t.Fatal("centroid", i, d, runner)
	}
	far := make([]float32, len(c0.Centroid))
	for j := range far {
		far[j] = -c0.Centroid[j]
	}
	if i, d, _ := Nearest(far, res.Clusters[:1]); i != -1 || d < 1.9 {
		t.Fatal("the opposite of a centroid joined its topic", i, d)
	}
	if i, d, runner := Nearest(c0.Centroid, nil); i != -1 || d != -1 || runner != -1 {
		t.Fatal("no clusters", i, d, runner)
	}
	// The radius is the 95th percentile of the leave-one-out distances,
	// widened: nearly every member is inside it.
	inside := 0
	for _, m := range c0.Members {
		if CosineDistance(vectors[m], c0.Centroid) <= c0.Radius {
			inside++
		}
	}
	if inside != len(c0.Members) {
		t.Fatal("a member is outside its own radius", inside, len(c0.Members))
	}
	if r := Radius(vectors, nil); r != minRadius {
		t.Fatal("radius of nothing", r)
	}
}

func TestProject2DIsStableAndBounded(t *testing.T) {
	vectors, truth := blobs(21, 128, []int{30, 30, 30}, 0.05, 0)
	a, b := Project2D(vectors, 42), Project2D(vectors, 42)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two projections of the same cohort differ")
	}
	var centre [3][2]float64
	for i, p := range a {
		if math.Abs(float64(p[0])) > 1.0001 || math.Abs(float64(p[1])) > 1.0001 || math.IsNaN(float64(p[0])) {
			t.Fatal("coordinate out of range", p)
		}
		centre[truth[i]][0] += float64(p[0]) / 30
		centre[truth[i]][1] += float64(p[1]) / 30
	}
	// Three separate groups stay apart on the plane.
	for i := 0; i < 3; i++ {
		for j := i + 1; j < 3; j++ {
			if math.Hypot(centre[i][0]-centre[j][0], centre[i][1]-centre[j][1]) < 0.3 {
				t.Fatal("groups collapsed on the plane", centre)
			}
		}
	}
	if p := Project2D(vectors[:1], 1); p[0] != [2]float32{} {
		t.Fatal("one point is not at the origin")
	}
	same := [][]float32{{1, 0}, {1, 0}, {1, 0}}
	if p := Project2D(same, 1); p[1] != [2]float32{} {
		t.Fatal("a cohort with no spread is not at the origin")
	}
}

func TestMatchKeepsIdentityByMajorityBothWays(t *testing.T) {
	ids := func(prefix string, from, to int) []string {
		var out []string
		for i := from; i < to; i++ {
			out = append(out, prefix+string(rune('a'+i%26))+string(rune('0'+i/26)))
		}
		return out
	}
	previous := map[string][]string{"t1": ids("x", 0, 40), "t2": ids("y", 0, 30), "t3": ids("z", 0, 20)}
	// Unchanged members, in another order, with new units added.
	same := Match(previous, [][]string{append(ids("y", 0, 30), "new1"), ids("x", 0, 40), ids("z", 0, 20)})
	if !reflect.DeepEqual(same, []string{"t2", "t1", "t3"}) {
		t.Fatal("unchanged", same)
	}
	// A split: the larger part keeps the identity, the smaller is new.
	split := Match(previous, [][]string{ids("x", 0, 25), ids("x", 25, 40), ids("y", 0, 30)})
	if !reflect.DeepEqual(split, []string{"t1", "", "t2"}) {
		t.Fatal("split", split)
	}
	// A merge: the merged cluster keeps the topic that gave it most; the
	// other topic has no successor.
	merge := Match(previous, [][]string{append(ids("x", 0, 40), ids("y", 0, 30)...)})
	if !reflect.DeepEqual(merge, []string{"t1"}) {
		t.Fatal("merge", merge)
	}
	// No majority either way: a new topic.
	mixed := Match(previous, [][]string{append(append(ids("x", 0, 10), ids("y", 0, 10)...), ids("z", 0, 10)...)})
	if mixed[0] != "" {
		t.Fatal("a cluster with no majority kept an identity", mixed)
	}
	// Members that left the cohort do not vote against the continuation.
	left := Match(previous, [][]string{ids("x", 0, 12)})
	if left[0] != "t1" {
		t.Fatal("a topic whose other members expired lost its identity", left)
	}
	if got := Match(nil, [][]string{{"a"}}); got[0] != "" {
		t.Fatal("no previous topics", got)
	}
}

func TestSummaryContract(t *testing.T) {
	facets := []Facet{}
	for _, f := range Builtin() {
		facets = append(facets, f)
	}
	instructions := SummaryInstructions(facets)
	for _, want := range []string{`member "intent"`, `member "sentiment"`, "Labels: Negative, Mixed, Neutral, Positive.", `member "issues"`} {
		if !strings.Contains(instructions, want) {
			t.Fatal("instructions lack", want)
		}
	}
	if strings.Contains(instructions, "signals") {
		t.Fatal("the model-free facet is in the model's instructions")
	}
	schema, _ := json.Marshal(SummarySchema(facets))
	if strings.Contains(string(schema), "signals") || !strings.Contains(string(schema), `"enum":["Completed"`) {
		t.Fatal("schema", string(schema))
	}
	// Intent may not be not_applicable.
	if strings.Count(string(schema), `"not_applicable"`) != 3 {
		t.Fatal("status lists", string(schema))
	}
	answer := "```json\n" + `{"intent":{"notes":"n","status":"applicable","label":"","summary":"Export last quarter's orders to a file"},
"sentiment":{"notes":"n","status":"applicable","label":"negative","summary":"Negative: user objected to the answer's length."},
"outcome":{"notes":"n","status":"applicable","label":"","summary":"Unconfirmed: claimed the export was delivered with no result."},
"issues":{"notes":"n","status":"not_applicable","label":"","summary":"ignored"}}` + "\n```"
	got, err := ParseSummary(answer, facets)
	if err != nil {
		t.Fatal(err)
	}
	if got["sentiment"].Label != "Negative" || got["outcome"].Label != "Unconfirmed" || got["intent"].Label != "" || got["issues"].Summary != "" || got["issues"].State != StateNotApplicable {
		t.Fatalf("%+v", got)
	}
	if _, ok := got["signals"]; ok {
		t.Fatal("the model-free facet was read from the model")
	}
	for name, bad := range map[string]string{
		"not json":            `nope`,
		"missing facet":       `{"intent":{"status":"applicable","summary":"x"}}`,
		"empty summary":       strings.Replace(answer, "Export last quarter's orders to a file", "", 1),
		"label outside list":  strings.Replace(strings.Replace(answer, `"negative"`, `"angry"`, 1), "Negative:", "Angry:", 1),
		"intent not applies":  strings.Replace(answer, `"intent":{"notes":"n","status":"applicable"`, `"intent":{"notes":"n","status":"not_applicable"`, 1),
		"status outside list": strings.Replace(answer, `"status":"not_applicable"`, `"status":"maybe"`, 1),
	} {
		if _, err := ParseSummary(strings.Trim(bad, "`json\n"), facets); !errors.Is(err, ErrSummaryContract) {
			t.Fatal(name, "accepted:", err)
		}
	}
	long := strings.Replace(answer, "Export last quarter's orders to a file", strings.Repeat("é", 500), 1)
	if got, err := ParseSummary(long, facets); err != nil || len(got["intent"].Summary) > MaxSummaryChars || !strings.HasSuffix(got["intent"].Summary, "é") {
		t.Fatal("a long summary is not cut at a rune boundary", err)
	}
}

func TestNamingContract(t *testing.T) {
	examples := []Example{{"u1", "Export orders to a file"}, {"u2", "Export invoices as CSV"}, {"u3", "Download a report"}}
	facet, _ := BuiltinFacet(FacetIntent)
	req := NamingRequest(facet, examples, "Export Data", []string{"Reset Password", "Check Shipment"})
	for _, want := range []string{"Facet: Intent.", `called "Export Data" before`, `"Check Shipment", "Reset Password"`, "- [u2] Export invoices as CSV"} {
		if !strings.Contains(req, want) {
			t.Fatal("request lacks", want, "\n", req)
		}
	}
	got, err := ParseNaming(`{"name":"  Export  Data To Files ","description":"Runs that ask for data as a downloadable file.","evidence":["u2","[u1]","made-up","u2"]}`, examples)
	if err != nil || got.Name != "Export Data To Files" || !reflect.DeepEqual(got.Evidence, []string{"u2", "u1"}) {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{`{}`, `{"name":"","description":"d","evidence":["u1"]}`, `{"name":"Export Data","description":"d","evidence":["nobody"]}`,
		`{"name":"one two three four five six seven eight nine ten","description":"d","evidence":["u1"]}`, `not json`} {
		if _, err := ParseNaming(bad, examples); !errors.Is(err, ErrNamingContract) {
			t.Fatal("accepted", bad)
		}
	}
	if got := UniqueName("Export Data", []string{"export data", "Export Data 2"}); got != "Export Data 3" {
		t.Fatal(got)
	}
	if got := UniqueName("Export Data", []string{"Other"}); got != "Export Data" {
		t.Fatal(got)
	}
}

func TestSignalLabelTakesTheMostSevere(t *testing.T) {
	cases := []struct {
		facts SignalFacts
		want  string
	}{
		{SignalFacts{}, "Clean"},
		{SignalFacts{FellBack: true}, "Fallback"},
		{SignalFacts{FellBack: true, ToolErrors: 2}, "Tool error"},
		{SignalFacts{ToolErrors: 1, ProviderErrors: 1}, "Provider error"},
		{SignalFacts{ContentFilter: true}, "Content filter"},
		{SignalFacts{Timeout: true, ProviderErrors: 3}, "Timeout"},
		{SignalFacts{AnswerCut: true, Timeout: true}, "Answer cut"},
		{SignalFacts{GuardrailBlocked: true, AnswerCut: true}, "Guardrail block"},
	}
	for _, c := range cases {
		if got := SignalLabel(c.facts); got != c.want {
			t.Fatalf("%+v: %s, want %s", c.facts, got, c.want)
		}
	}
	for _, l := range SignalLabels {
		if SignalDescriptions[l] == "" {
			t.Fatal("no description for", l)
		}
	}
	for _, f := range Builtin() {
		for _, l := range f.Labels {
			if LabelDescriptions[f.Key][l] == "" {
				t.Fatal("no description for", f.Key, l)
			}
		}
	}
}

func TestGroupingContract(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	got, err := ParseGrouping(`{"parents":[{"name":"Billing Questions","topic_ids":["a","b","zz"]},{"name":"billing questions","topic_ids":["c","d","a"]},{"name":"Alone","topic_ids":["e"]}]}`, ids)
	if err != nil || len(got) != 2 || got[0].Name != "Billing Questions" || got[1].Name != "billing questions 2" || !reflect.DeepEqual(got[0].TopicIDs, []string{"a", "b"}) || !reflect.DeepEqual(got[1].TopicIDs, []string{"c", "d"}) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := ParseGrouping(`nope`, ids); !errors.Is(err, ErrNamingContract) {
		t.Fatal("accepted")
	}
	facet, _ := BuiltinFacet(FacetIntent)
	if req := GroupingRequest(facet, []Example{{"a", "Runs that ask for a refund."}}, map[string]string{"a": "Refund Requests"}); !strings.Contains(req, "- [a] Refund Requests: Runs that ask for a refund.") {
		t.Fatal(req)
	}
}

func TestRenderTranscript(t *testing.T) {
	first := json.RawMessage(`[{"role":"system","content":"You are a support agent."},{"role":"user","content":[{"type":"text","text":"Where is my order?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]`)
	second := json.RawMessage(`[{"role":"system","content":"You are a support agent."},{"role":"user","content":[{"type":"text","text":"Where is my order?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},
{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup_order","arguments":"{\"id\": 7}"}}]},
{"role":"tool","tool_call_id":"c1","content":"` + strings.Repeat("in transit ", 100) + `"},
{"role":"assistant","content":[{"type":"thinking","thinking":"secret reasoning"},{"type":"text","text":"It is in transit."}]},
{"role":"user","content":"Thanks!"}]`)
	got := RenderTranscript([]Turn{{Input: first, Output: ""}, {Input: second, Output: "You are welcome."}})
	for _, want := range []string{"system: You are a support agent.", "user: Where is my order?", "user: [image_url]", `assistant called tool lookup_order({"id": 7})`, "tool result: in transit", "assistant: It is in transit.", "user: Thanks!", "assistant: You are welcome."} {
		if !strings.Contains(got, want) {
			t.Fatalf("transcript lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "secret reasoning") || strings.Contains(got, "base64") {
		t.Fatal("reasoning or inline media in the transcript")
	}
	if strings.Count(got, "Where is my order?") != 1 {
		t.Fatal("the resent history is repeated")
	}
	if len(got) > 1400 {
		t.Fatal("a tool result is not bounded", len(got))
	}
	// Messages and Responses shapes.
	other := RenderTranscript([]Turn{{Input: json.RawMessage(`[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"42 rows"}]}]},{"type":"function_call","name":"export","arguments":"{}"},{"type":"function_call_output","output":"done"},{"type":"reasoning","summary":[]}]`), Output: "ok"},
		{Input: json.RawMessage(`"plain question"`), Output: ""}})
	for _, want := range []string{"tool result: 42 rows", "assistant called tool export({})", "tool result: done", "user: plain question"} {
		if !strings.Contains(other, want) {
			t.Fatalf("transcript lacks %q:\n%s", want, other)
		}
	}
	if RenderTranscript(nil) != "" || RenderTranscript([]Turn{{Input: json.RawMessage(`{"not":"a list"}`)}}) != "" {
		t.Fatal("an unreadable input is not empty")
	}
}

// BenchmarkFit measures one fit at the admission limit of a live map.
func BenchmarkFit(b *testing.B) {
	sizes := make([]int, 40)
	for i := range sizes {
		sizes[i] = 500
	}
	vectors, _ := blobs(1, 1024, sizes, 0.012, 0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Fit(vectors, FitOptions{MinMembers: 15, MaxTopics: 50, Seed: 42})
	}
}
