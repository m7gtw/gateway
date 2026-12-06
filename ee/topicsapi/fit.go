package topicsapi

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// A fit: for each facet of a map, read the cohort of stored
// summaries, cluster it, keep the identity of the topics that continue,
// name the ones that are new or changed, and publish topics and
// assignments in one transaction. No transcript is read here: clustering
// reads embeddings and labels, naming reads summaries.

const (
	// topicNamingExamples is how many summaries, the nearest to its
	// centroid, the naming model reads of a topic.
	topicNamingExamples = 12
	// topicRenameOverlap: a continued topic whose members are at least
	// this share the same keeps its name without a call.
	topicRenameOverlap = 0.7
	// topicCohortSmall: the fewest applicable summaries any fit takes.
	topicCohortSmall = config.TopicsSmallSampleMinSummaries
)

// topicFacetFit is what a fit did for one facet, kept in the run's detail.
type topicFacetFit struct {
	Cohort      int     `json:"cohort"`
	Topics      int     `json:"topics"`
	NewTopics   int     `json:"new_topics"`
	Retired     int     `json:"retired"`
	Outliers    int     `json:"outliers"`
	K           int     `json:"k,omitempty"`
	Silhouette  float64 `json:"silhouette,omitempty"`
	MinMembers  int     `json:"min_members,omitempty"`
	SmallSample bool    `json:"small_sample,omitempty"`
	// Truncated: the cohort held more than fit_max_summaries; the newest
	// were taken.
	Truncated   bool   `json:"truncated,omitempty"`
	NamingCalls int    `json:"naming_calls,omitempty"`
	Skipped     string `json:"skipped,omitempty"`
	FitMS       int64  `json:"fit_ms"`
	// NamingChecks counts the looks at the budget and the lease while
	// naming (topicNamingCheckEvery).
	NamingChecks int `json:"-"`
}

type cohortKey struct{ team, unit string }

func (k cohortKey) String() string { return k.team + "\x00" + k.unit }

// fitTopicMap runs one fit of a map over all its facets and records it.
func (s *module) fitTopicMap(ctx context.Context, c *config.Config, set config.AppliedTopics, m store.TopicMap, facets []topics.Facet, kind string) {
	runID, err := store.NewTopicRunID()
	if err != nil {
		return
	}
	if err := s.Store().StartTopicRun(ctx, runID, m.ID, kind); err != nil {
		s.Log().ErrorContext(ctx, "topics_fit_start_failed", "map", m.ID, "error", err)
		return
	}
	started := time.Now()
	detail := map[string]topicFacetFit{}
	status, message := "succeeded", ""
	published := 0
	for _, f := range facets {
		if !f.ModelFree && !s.topicBudgetOK(ctx, set, m) {
			status, message = "failed", "the daily budget was reached before the fit of facet "+f.Key
			break
		}
		fit, err := s.fitTopicFacet(ctx, c, set, m, f, runID)
		detail[f.Key] = fit
		var failure *topicCallError
		switch {
		case errors.Is(err, errTopicFitStopped):
			status, message = "failed", "the fit of facet "+f.Key+" stopped: the daily budget was reached, or the map was paused or taken by another replica"
		case errors.As(err, &failure) && failure.pause:
			status, message = "failed", failure.code+": the naming model call was refused ("+strconv.Itoa(failure.status)+")"
			s.pauseTopicMap(ctx, m, store.TopicMapPausedProvider, message)
		case err != nil:
			status, message = "failed", "the fit of facet "+f.Key+" could not be published"
			s.Log().ErrorContext(ctx, "topics_fit_failed", "map", m.ID, "facet", f.Key, "run", runID, "error", err)
		}
		if err != nil {
			break
		}
		if fit.Skipped == "" {
			published++
		}
		if ok, _ := s.Store().RenewTopicMapLease(ctx, m.ID, s.WorkOwner()); !ok && ctx.Err() == nil {
			status, message = "failed", "the map was paused, deleted or taken by another replica during the fit"
			break
		}
	}
	if status == "succeeded" && published == 0 {
		status, message = "skipped", "no facet had enough applicable summaries"
	}
	wctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.Store().FinishTopicRun(wctx, runID, m.ID, status, map[string]any{"facets": detail}, message); err != nil {
		s.Log().ErrorContext(ctx, "topics_fit_finish_failed", "map", m.ID, "run", runID, "error", err)
	}
	s.Log().InfoContext(ctx, "topics_fit", "map", m.ID, "run", runID, "kind", kind, "status", status, "facets", len(detail), "duration_ms", time.Since(started).Milliseconds())
	if m.Kind == store.TopicMapSnapshot {
		// A snapshot is fitted once and frozen.
		final, reason := store.TopicMapComplete, ""
		if status != "succeeded" {
			final, reason = store.TopicMapFailed, message
		}
		if _, err := s.Store().SetTopicMapStatus(wctx, m.ID, final, reason); err != nil {
			s.Log().ErrorContext(ctx, "topics_snapshot_close_failed", "map", m.ID, "error", err)
		}
	}
}

// topicNamingCheckEvery is how many naming calls a fit makes between two
// looks at the budget and the lease.
const topicNamingCheckEvery = 10

// topicNamingCheckAfter bounds the time between two such looks, well
// inside the map's lease (store.TopicMapLease), for a slow naming model.
const topicNamingCheckAfter = time.Minute

// errTopicFitStopped ends a fit whose budget ran out or whose lease was
// lost while it named topics; nothing of it is published.
var errTopicFitStopped = errors.New("topics fit stopped")

// fitTopicFacet fits one facet of a map and publishes it.
func (s *module) fitTopicFacet(ctx context.Context, c *config.Config, set config.AppliedTopics, m store.TopicMap, f topics.Facet, runID string) (topicFacetFit, error) {
	started := time.Now()
	out := topicFacetFit{}
	from, to := time.Now().AddDate(0, 0, -set.WindowDays), time.Now().Add(time.Minute)
	if m.Kind == store.TopicMapSnapshot {
		from, to = *m.WindowFrom, *m.WindowTo
	}
	model, dims := set.EmbeddingModel, set.EmbeddingDimensions
	if f.ModelFree {
		model, dims = "", 0
	}
	cohort, err := s.Store().TopicCohort(ctx, m, store.FacetVersion{Key: f.Key, Version: f.Version}, from, to, model, dims, set.FitMaxSummaries)
	if err != nil {
		return out, err
	}
	if len(cohort) > set.FitMaxSummaries {
		cohort, out.Truncated = cohort[:set.FitMaxSummaries], true
	}
	out.Cohort = len(cohort)
	if len(cohort) < topicCohortSmall && !f.ModelFree {
		out.Skipped = "too_few_summaries"
		return out, nil
	}
	if len(cohort) == 0 {
		out.Skipped = "too_few_summaries"
		return out, nil
	}
	minMembers := set.MinTopicMembers
	if m.SmallSample || len(cohort) < set.MinSummaries {
		minMembers, out.SmallSample = topics.SmallSampleMinMembers, true
	}
	out.MinMembers = minMembers
	// What was published before: identities to continue.
	previous, err := s.Store().ListTopics(ctx, m.ID, f.Key, false, false)
	if err != nil {
		return out, err
	}
	before, err := s.Store().ListTopicAssignments(ctx, store.TopicAssignmentFilter{MapID: m.ID, Facet: f.Key, Limit: 4 * set.FitMaxSummaries})
	if err != nil {
		return out, err
	}
	prevMembers := map[string][]string{}
	prevTopicOf := map[string]string{}
	for _, a := range before {
		key := cohortKey{a.TeamID, a.UnitID}.String()
		prevTopicOf[key] = a.TopicID
		if a.TopicID != "" {
			prevMembers[a.TopicID] = append(prevMembers[a.TopicID], key)
		}
	}
	prevByID := map[string]store.Topic{}
	for _, t := range previous {
		prevByID[t.ID] = t
	}
	keys := make([]string, len(cohort))
	vectors := make([][]float32, len(cohort))
	embedded := true
	for i, r := range cohort {
		keys[i] = cohortKey{r.TeamID, r.UnitID}.String()
		vectors[i] = r.Embedding
		embedded = embedded && len(r.Embedding) > 0 && len(r.Embedding) == len(cohort[0].Embedding)
	}
	var xy [][2]float32
	if embedded {
		xy = topics.Project2D(vectors, topics.DefaultSeed)
	}
	// plan: the topics of this fit and each unit's topic index (-1: none).
	type planned struct {
		topic     store.Topic
		members   []int
		continue_ string
	}
	var plan []planned
	place := make([]int, len(cohort))
	for i := range place {
		place[i] = -1
	}
	if f.Labeled() {
		byLabel := map[string][]int{}
		for i, r := range cohort {
			byLabel[r.Label] = append(byLabel[r.Label], i)
		}
		for _, label := range f.Labels {
			group := byLabel[label]
			if len(group) == 0 {
				continue
			}
			t := store.Topic{Kind: store.TopicKindLabel, Label: label, Name: label, Description: topics.LabelDescriptions[f.Key][label], Named: true}
			for _, p := range previous {
				if p.Kind == store.TopicKindLabel && p.Label == label {
					t.ID = p.ID
				}
			}
			if embedded {
				t.Centroid, t.Radius = topicCentroid(vectors, group)
			}
			parent := len(plan)
			plan = append(plan, planned{topic: t, members: group})
			for _, i := range group {
				place[i] = parent
			}
			// A large label is clustered inside; its clusters are children
			// of the label's topic, and a unit in none of them stays with
			// the label.
			if !embedded || set.LabelSplitMin == 0 || len(group) < set.LabelSplitMin {
				continue
			}
			sub := make([][]float32, len(group))
			for j, i := range group {
				sub[j] = vectors[i]
			}
			res := topics.Fit(sub, topics.FitOptions{MinMembers: minMembers, MaxTopics: set.MaxTopicsPerFacet, Seed: topics.DefaultSeed})
			if len(res.Clusters) < 2 {
				continue
			}
			for _, cl := range res.Clusters {
				members := make([]int, len(cl.Members))
				for j, local := range cl.Members {
					members[j] = group[local]
					place[group[local]] = len(plan)
				}
				plan = append(plan, planned{topic: store.Topic{Kind: store.TopicKindCluster, Label: label, Centroid: cl.Centroid, Radius: cl.Radius, ParentID: "\x00" + strconv.Itoa(parent)}, members: members})
			}
		}
	} else {
		if !embedded {
			out.Skipped = "embeddings_missing"
			return out, nil
		}
		res := topics.Fit(vectors, topics.FitOptions{MinMembers: minMembers, MaxTopics: set.MaxTopicsPerFacet, Seed: topics.DefaultSeed})
		out.K, out.Silhouette = res.K, res.Silhouette
		for _, cl := range res.Clusters {
			for _, i := range cl.Members {
				place[i] = len(plan)
			}
			plan = append(plan, planned{topic: store.Topic{Kind: store.TopicKindCluster, Centroid: cl.Centroid, Radius: cl.Radius}, members: cl.Members})
		}
	}
	// Continuity of the clusters (labels continue by their label).
	var clusterIdx []int
	var clusterMembers [][]string
	clusterPrev := map[string][]string{}
	for id, members := range prevMembers {
		if p, ok := prevByID[id]; ok && p.Kind == store.TopicKindCluster {
			clusterPrev[id] = members
		}
	}
	for i, p := range plan {
		if p.topic.Kind != store.TopicKindCluster {
			continue
		}
		names := make([]string, len(p.members))
		for j, at := range p.members {
			names[j] = keys[at]
		}
		clusterIdx = append(clusterIdx, i)
		clusterMembers = append(clusterMembers, names)
	}
	for j, id := range topics.Match(clusterPrev, clusterMembers) {
		plan[clusterIdx[j]].continue_ = id
	}
	// Names in use: the ones this fit has given so far, and the names
	// people pinned, which no other topic may take.
	taken := []string{}
	continues := map[string]bool{}
	for _, p := range plan {
		continues[p.continue_] = true
	}
	for _, p := range previous {
		if p.NamePinned && continues[p.ID] {
			taken = append(taken, p.Name)
		}
	}
	checked := time.Now()
	for i := range plan {
		p := &plan[i]
		t := &p.topic
		t.MemberCount = len(p.members)
		if t.Kind == store.TopicKindLabel {
			if t.ID == "" {
				if t.ID, err = store.NewTopicIDValue(); err != nil {
					return out, err
				}
				out.NewTopics++
			}
			taken = append(taken, t.Name)
			continue
		}
		prev, continued := prevByID[p.continue_]
		if continued {
			t.ID = prev.ID
		} else {
			if t.ID, err = store.NewTopicIDValue(); err != nil {
				return out, err
			}
			out.NewTopics++
		}
		// A continued topic whose members barely changed keeps its name.
		if continued && prev.Named && (prev.NamePinned || topicOverlap(prevMembers[prev.ID], clusterMembersOf(keys, p.members)) >= topicRenameOverlap) && (prev.NamePinned || !containsFold(taken, prev.Name)) {
			t.Name, t.Description, t.Named, t.Representatives = prev.Name, prev.Description, true, prev.Representatives
			if !prev.NamePinned {
				taken = append(taken, t.Name)
			}
			continue
		}
		previousName := ""
		if continued && prev.Named {
			previousName = prev.Name
		}
		// A fit names up to max_topics_per_facet topics: every few calls
		// the budget is looked at again and the lease renewed, so a long
		// naming pass neither runs past the day's budget nor outlives its
		// lease into a second replica's fit of the same map.
		if out.NamingCalls >= topicNamingCheckEvery*(out.NamingChecks+1) || time.Since(checked) > topicNamingCheckAfter {
			out.NamingChecks++
			checked = time.Now()
			if !s.topicBudgetOK(ctx, set, m) {
				return out, errTopicFitStopped
			}
			if ok, _ := s.Store().RenewTopicMapLease(ctx, m.ID, s.WorkOwner()); !ok {
				return out, errTopicFitStopped
			}
		}
		named, reps, calls, err := s.nameTopic(ctx, set, m, f, runID, i, cohort, p.members, previousName, taken)
		out.NamingCalls += calls
		if err != nil {
			var failure *topicCallError
			if errors.As(err, &failure) && failure.pause {
				return out, err
			}
			// A name the model could not give (a content filter, an answer
			// outside the contract) is a placeholder, not a failed fit.
			s.Log().WarnContext(ctx, "topics_naming_failed", "map", m.ID, "facet", f.Key, "run", runID, "error", err)
			t.Name, t.Description, t.Named = topics.UniqueName("Unnamed topic", taken), "", false
		} else {
			t.Name, t.Description, t.Named, t.Representatives = topics.UniqueName(named.Name, taken), named.Description, true, reps
		}
		taken = append(taken, t.Name)
	}
	// Children name their parent by its ID now that it has one.
	for i := range plan {
		if id := plan[i].topic.ParentID; strings.HasPrefix(id, "\x00") {
			at, _ := strconv.Atoi(id[1:])
			plan[i].topic.ParentID = plan[at].topic.ID
		}
	}
	fit := store.TopicFit{Map: m, Facet: f.Key, FacetVersion: f.Version, RunID: runID}
	for _, p := range plan {
		fit.Topics = append(fit.Topics, p.topic)
	}
	// Parents the naming model proposes over a facet with many topics.
	if !f.Labeled() && len(plan) > topics.GroupingMinTopics {
		if !s.topicBudgetOK(ctx, set, m) {
			return out, errTopicFitStopped
		}
		if ok, _ := s.Store().RenewTopicMapLease(ctx, m.ID, s.WorkOwner()); !ok {
			return out, errTopicFitStopped
		}
		groups, calls := s.groupTopics(ctx, set, m, f, runID, fit.Topics, previous)
		out.NamingCalls += calls
		fit.Topics = groups
	}
	for i, r := range cohort {
		a := store.TopicAssignment{TeamID: r.TeamID, UnitID: r.UnitID, OrganizationID: r.OrganizationID, UnitStart: r.UnitStart}
		if place[i] >= 0 {
			t := plan[place[i]].topic
			a.TopicID = t.ID
			if len(t.Centroid) > 0 && embedded {
				d := topics.CosineDistance(vectors[i], t.Centroid)
				a.Distance = &d
			}
		} else {
			out.Outliers++
		}
		if xy != nil {
			x, y := xy[i][0], xy[i][1]
			a.X, a.Y = &x, &y
		}
		fit.Assignments = append(fit.Assignments, a)
	}
	if err := s.Store().PublishTopicFit(ctx, fit); err != nil {
		return out, err
	}
	kept := map[string]bool{}
	for _, t := range fit.Topics {
		kept[t.ID] = true
		if t.Kind != store.TopicKindGroup {
			out.Topics++
		}
	}
	for _, p := range previous {
		if !kept[p.ID] {
			out.Retired++
		}
	}
	out.FitMS = time.Since(started).Milliseconds()
	// Units placed for the first time: the event, the metric and the
	// evaluator rules that wait for a topic.
	var fresh []store.TopicAssignment
	for i, a := range fit.Assignments {
		if _, was := prevTopicOf[keys[i]]; !was {
			a.MapID, a.Facet, a.UnitType = m.ID, f.Key, m.Unit
			fresh = append(fresh, a)
		}
	}
	s.noteTopicAssignments(ctx, c, m, fit.Topics, fresh, "initial")
	return out, nil
}

func clusterMembersOf(keys []string, members []int) []string {
	out := make([]string, len(members))
	for i, at := range members {
		out[i] = keys[at]
	}
	return out
}

// topicOverlap is the share of the union two member lists have in common.
func topicOverlap(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	in := make(map[string]bool, len(a))
	for _, v := range a {
		in[v] = true
	}
	shared := 0
	for _, v := range b {
		if in[v] {
			shared++
		}
	}
	return float64(shared) / float64(len(a)+len(b)-shared)
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// topicCentroid is the unit mean direction and the serving radius of a
// group of the cohort.
func topicCentroid(vectors [][]float32, members []int) ([]float32, float32) {
	sum := make([]float32, len(vectors[members[0]]))
	for _, m := range members {
		for j, x := range vectors[m] {
			sum[j] += x
		}
	}
	if !topics.Normalize(sum) {
		return nil, 0
	}
	return sum, topics.Radius(vectors, members)
}

// nameTopic asks the naming model for a topic's name and description from
// the summaries nearest to its centroid. Only summaries are read: text the
// summary model wrote from the masked sent view. A name another topic of
// the facet holds is asked again once with the names in use.
func (s *module) nameTopic(ctx context.Context, set config.AppliedTopics, m store.TopicMap, f topics.Facet, runID string, index int, cohort []store.TopicCohortRow, members []int, previousName string, taken []string) (topics.Named, []store.TopicRepresentative, int, error) {
	c := s.Running()
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil || len(keys) == 0 {
		return topics.Named{}, nil, 0, s.ErrContentKeyMissing()
	}
	chosen := members
	if len(chosen) > topicNamingExamples {
		chosen = chosen[:topicNamingExamples]
	}
	byTeam := map[string][]string{}
	for _, at := range chosen {
		byTeam[cohort[at].TeamID] = append(byTeam[cohort[at].TeamID], cohort[at].UnitID)
	}
	var examples []topics.Example
	owner := map[string]store.TopicRepresentative{}
	for team, ids := range byTeam {
		rows, err := s.Store().ListTopicSummaries(ctx, store.TopicSummaryFilter{Map: m, Facet: f.Key, UnitIDs: ids, Limit: 200})
		if err != nil {
			return topics.Named{}, nil, 0, err
		}
		for _, r := range rows {
			if r.TeamID != team || r.FacetVersion != f.Version {
				continue
			}
			text, err := s.OpenTopicSummary(keys, r.TopicSummary)
			if err != nil || text == "" {
				continue
			}
			id := "s" + strconv.Itoa(len(examples)+1)
			examples = append(examples, topics.Example{ID: id, Summary: text})
			owner[id] = store.TopicRepresentative{TeamID: r.TeamID, UnitID: r.UnitID}
		}
	}
	if len(examples) == 0 {
		return topics.Named{}, nil, 0, errors.New("no readable summary to name the topic from")
	}
	sort.Slice(examples, func(i, j int) bool { return examples[i].ID < examples[j].ID })
	team := m.TeamID
	if team == "" {
		team = cohort[members[0]].TeamID
	}
	caller := topicCaller(m.ID, team, set.NamingModel, "route:chat")
	calls := 0
	var named topics.Named
	for try := 0; try < 2; try++ {
		var avoid []string
		if try > 0 {
			avoid = taken
		}
		content, err := s.topicChat(ctx, caller, helperTopicNaming, "", "topics.naming."+runID+"."+f.Key+"."+strconv.Itoa(index)+"."+strconv.Itoa(try), set.NamingModel, topics.NamingInstructions(), topics.NamingRequest(f, examples, previousName, avoid), topics.NamingSchema(), 200)
		calls++
		if err != nil {
			return named, nil, calls, err
		}
		if named, err = topics.ParseNaming(content, examples); err != nil {
			if try == 1 {
				return named, nil, calls, err
			}
			continue
		}
		if !containsFold(taken, named.Name) {
			break
		}
	}
	if named.Name == "" {
		return named, nil, calls, topics.ErrNamingContract
	}
	reps := make([]store.TopicRepresentative, 0, len(named.Evidence))
	for _, id := range named.Evidence {
		reps = append(reps, owner[id])
	}
	return named, reps, calls, nil
}

// groupTopics asks the naming model for parents over a facet's topics and
// returns the topics with their parents set and the parents added. A call
// that fails leaves the topics flat: parents are a convenience.
func (s *module) groupTopics(ctx context.Context, set config.AppliedTopics, m store.TopicMap, f topics.Facet, runID string, list, previous []store.Topic) ([]store.Topic, int) {
	var examples []topics.Example
	names := map[string]string{}
	ids := []string{}
	short := map[string]string{}
	for i, t := range list {
		if !t.Named {
			continue
		}
		id := "t" + strconv.Itoa(i+1)
		short[id] = t.ID
		ids = append(ids, id)
		names[id] = t.Name
		examples = append(examples, topics.Example{ID: id, Summary: t.Description})
	}
	if len(examples) <= topics.GroupingMinTopics {
		return list, 0
	}
	team := m.TeamID
	if team == "" {
		for _, t := range list {
			if len(t.Representatives) > 0 {
				team = t.Representatives[0].TeamID
				break
			}
		}
	}
	if team == "" {
		return list, 0
	}
	content, err := s.topicChat(ctx, topicCaller(m.ID, team, set.NamingModel, "route:chat"), helperTopicNaming, "", "topics.naming."+runID+"."+f.Key+".parents", set.NamingModel, topics.GroupingInstructions(), topics.GroupingRequest(f, examples, names), topics.GroupingSchema(), 600)
	if err != nil {
		return list, 1
	}
	parents, err := topics.ParseGrouping(content, ids)
	if err != nil {
		return list, 1
	}
	taken := []string{}
	for _, t := range list {
		taken = append(taken, t.Name)
	}
	at := map[string]int{}
	for i, t := range list {
		at[t.ID] = i
	}
	for _, p := range parents {
		group := store.Topic{Kind: store.TopicKindGroup, Name: topics.UniqueName(p.Name, taken), Named: true}
		// A parent of the same name continues.
		for _, old := range previous {
			if old.Kind == store.TopicKindGroup && strings.EqualFold(old.Name, p.Name) {
				group.ID = old.ID
			}
		}
		if group.ID == "" {
			if group.ID, err = store.NewTopicIDValue(); err != nil {
				return list, 1
			}
		}
		taken = append(taken, group.Name)
		for _, id := range p.TopicIDs {
			child := &list[at[short[id]]]
			child.ParentID = group.ID
			group.MemberCount += child.MemberCount
		}
		list = append(list, group)
	}
	return list, 1
}
