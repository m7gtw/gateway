// Package topics is the numeric and prompt core of Topics:
// clustering of summary embeddings into topics, the serving rule that
// assigns later units to a published topic, a two-dimensional projection
// for the scatter view, the matching that keeps a topic's identity across
// refits, the built-in facets and the model-free Signals facet.
//
// Everything here is pure Go and deterministic: the same vectors, options
// and seed give the same topics on every replica and every run. The
// package reads no clock, no network and no storage, and depends on
// nothing else in the gateway.
package topics

import (
	"math"
	"math/rand/v2"
	"sort"
)

// Defaults of a fit; the gateway passes its configured values.
const (
	DefaultMinMembers       = 15
	SmallSampleMinMembers   = 3
	DefaultMaxTopics        = 50
	DefaultSeed             = 42
	defaultIterations       = 30
	defaultSilhouetteSample = 800
	defaultProjectDims      = 64
	// radiusSlack widens the 95th-percentile leave-one-out distance of a
	// topic into its serving radius: the percentile alone would call one
	// member in twenty of every topic an outlier, however tight it is.
	radiusSlack = 1.25
	// minRadius is the smallest serving radius (cosine distance), so that a
	// topic of near-identical summaries still takes a paraphrase.
	minRadius = 0.02
	// maxSpread is the widest a topic may be: the 95th-percentile distance
	// of its members to their mean direction. k-means groups whatever is
	// left over, and a group of unrelated summaries is not a topic: its
	// members stay outliers.
	maxSpread = 0.65
	// tieBand: a larger number of topics wins over a smaller one whose
	// silhouette is within this share of the best. Finer topics are more
	// useful to a reader than a marginally better separation.
	tieBand = 0.02
)

// FitOptions are the settings of one fit.
type FitOptions struct {
	// MinMembers dissolves smaller clusters into outliers; it is also the
	// privacy floor of a published topic.
	MinMembers int
	// MaxTopics bounds the clusters a fit may return.
	MaxTopics int
	// Seed makes the fit reproducible.
	Seed uint64
	// Iterations bounds each k-means run; 0 is the default.
	Iterations int
	// SilhouetteSample bounds the points the choice of k is scored on.
	SilhouetteSample int
	// ProjectDims is the working dimension of the search for k: wider
	// vectors are reduced by a seeded random projection for that search
	// alone; centroids and radii are always computed in the full space.
	ProjectDims int
}

func (o FitOptions) normal() FitOptions {
	if o.MinMembers < 1 {
		o.MinMembers = DefaultMinMembers
	}
	if o.MaxTopics < 1 {
		o.MaxTopics = DefaultMaxTopics
	}
	if o.Seed == 0 {
		o.Seed = DefaultSeed
	}
	if o.Iterations < 1 {
		o.Iterations = defaultIterations
	}
	if o.SilhouetteSample < 16 {
		o.SilhouetteSample = defaultSilhouetteSample
	}
	if o.ProjectDims < 2 {
		o.ProjectDims = defaultProjectDims
	}
	return o
}

// Cluster is one fitted topic.
type Cluster struct {
	// Members are indexes into the fit's input, nearest to the centroid
	// first.
	Members []int
	// Centroid is the unit mean direction of the members.
	Centroid []float32
	// Radius is the cosine distance within which a later unit joins.
	Radius float32
}

// FitResult is what a fit found.
type FitResult struct {
	Clusters []Cluster
	// Assignment is, per input, its cluster index or -1 for an outlier.
	Assignment []int
	// Distance is the cosine distance of each input to its cluster's
	// centroid (to the nearest centroid for an outlier), RunnerUp the
	// distance to the second nearest; both -1 when there is no centroid.
	Distance, RunnerUp []float32
	// K is the number of clusters k-means was asked for, before small
	// ones dissolved; Silhouette its sampled score.
	K          int
	Silhouette float64
}

// Normalize scales v to unit length in place and reports whether it had a
// direction: a zero, NaN or infinite vector has none.
func Normalize(v []float32) bool {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return false
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return true
}

func dot(a, b []float32) float32 {
	var s float32
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	// Four accumulators: the compiler keeps them in registers, and the sum
	// order is fixed, so the result is the same on every machine.
	var s0, s1, s2, s3 float32
	for ; i+4 <= n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < n; i++ {
		s += a[i] * b[i]
	}
	return s + s0 + s1 + s2 + s3
}

// CosineDistance is 1 minus the cosine of two unit vectors, never negative.
func CosineDistance(a, b []float32) float32 {
	d := 1 - dot(a, b)
	if d < 0 {
		return 0
	}
	return d
}

// Fit clusters unit vectors into topics. Vectors must share one dimension;
// they are not modified. A cohort too small for two topics of MinMembers
// yields one topic, or none when it is smaller than MinMembers itself.
func Fit(vectors [][]float32, opts FitOptions) FitResult {
	o := opts.normal()
	n := len(vectors)
	res := FitResult{Assignment: make([]int, n), Distance: make([]float32, n), RunnerUp: make([]float32, n)}
	for i := range res.Assignment {
		res.Assignment[i], res.Distance[i], res.RunnerUp[i] = -1, -1, -1
	}
	if n == 0 || n < o.MinMembers {
		return res
	}
	work := project(vectors, o.ProjectDims, o.Seed)
	kmax := min(o.MaxTopics, n/o.MinMembers)
	var labels []int
	if kmax < 2 || spread(work) < 1e-6 {
		labels = make([]int, n)
		res.K = 1
	} else {
		sample := samplePoints(n, o.SilhouetteSample, o.Seed)
		best := -2.0
		type scored struct {
			k      int
			score  float64
			labels []int
		}
		var runs []scored
		for _, k := range candidates(kmax) {
			l := kmeans(work, k, o.Iterations, o.Seed+uint64(k)) // #nosec G115 -- k is a candidate cluster count, 2 to kmax
			s := silhouette(work, l, k, sample)
			runs = append(runs, scored{k, s, l})
			if s > best {
				best = s
			}
		}
		// The largest k within the tie band of the best score.
		for _, r := range runs {
			if r.score >= best-math.Abs(best)*tieBand && r.k >= res.K {
				res.K, res.Silhouette, labels = r.k, r.score, r.labels
			}
		}
	}
	// Centroids in the full space, refined there for two rounds so the
	// published centroid is the mean of what it holds.
	centroids := means(vectors, labels, res.K)
	if res.K > 1 {
		for round := 0; round < 2; round++ {
			changed := false
			for i, v := range vectors {
				if c := nearest(v, centroids); c != labels[i] {
					labels[i], changed = c, true
				}
			}
			centroids = means(vectors, labels, res.K)
			if !changed {
				break
			}
		}
	}
	// k-means may leave two separate groups in one cluster when its seeds
	// fell badly; a cluster that splits cleanly in two is split.
	// And it may cut one group in two when it was asked for one cluster
	// too many: two clusters that do not separate are one.
	if res.K > 1 {
		merged := mergeNear(work, labels, res.K, o)
		res.K = splitWide(work, labels, merged, o)
		centroids = means(vectors, labels, res.K)
	}
	res.Clusters = serve(vectors, labels, centroids, o.MinMembers, res.Assignment)
	for i, v := range vectors {
		_, res.Distance[i], res.RunnerUp[i] = Nearest(v, res.Clusters)
		if c := res.Assignment[i]; c >= 0 {
			res.Distance[i] = CosineDistance(v, res.Clusters[c].Centroid)
		}
	}
	return res
}

// splitSilhouette is how cleanly a cluster must fall into two halves to
// be split: one blob halves with a silhouette near zero, two separate
// groups with one near one.
const splitSilhouette = 0.5

// splitWide splits, in place, every cluster of labels that is really two:
// 2-means inside it separates two halves of at least MinMembers each with
// a silhouette of splitSilhouette or more. It returns the new number of
// labels, at most MaxTopics. One pass over the clusters, repeated while a
// split happened (a cluster of three groups is split twice).
func splitWide(work [][]float32, labels []int, k int, o FitOptions) int {
	for round := 0; round < 4; round++ {
		groups := make([][]int, k)
		for i, l := range labels {
			groups[l] = append(groups[l], i)
		}
		changed := false
		for c := 0; c < len(groups) && k < o.MaxTopics; c++ {
			group := groups[c]
			if len(group) < 2*o.MinMembers {
				continue
			}
			sub := make([][]float32, len(group))
			for j, i := range group {
				sub[j] = work[i]
			}
			if spread(sub) < 1e-6 {
				continue
			}
			halves := kmeans(sub, 2, o.Iterations, o.Seed+uint64(c)+uint64(round)*1000)
			sizes := [2]int{}
			for _, h := range halves {
				sizes[h]++
			}
			if sizes[0] < o.MinMembers || sizes[1] < o.MinMembers {
				continue
			}
			if silhouette(sub, halves, 2, samplePoints(len(sub), 200, o.Seed)) < splitSilhouette {
				continue
			}
			for j, i := range group {
				if halves[j] == 1 {
					labels[i] = k
				}
			}
			k++
			changed = true
		}
		if !changed {
			break
		}
	}
	return k
}

// mergeNear merges, in place, each cluster into its nearest neighbour
// when the two do not separate (the silhouette of the pair, as two
// clusters, is under splitSilhouette), and renumbers the labels without
// gaps. It returns the new number of labels.
func mergeNear(work [][]float32, labels []int, k int, o FitOptions) int {
	for round := 0; round < 4; round++ {
		centroids := means(work, labels, k)
		groups := make([][]int, k)
		for i, l := range labels {
			groups[l] = append(groups[l], i)
		}
		into := make([]int, k)
		for c := range into {
			into[c] = c
		}
		changed := false
		for c := 0; c < k; c++ {
			if centroids[c] == nil || into[c] != c || len(groups[c]) == 0 {
				continue
			}
			near, nearD := -1, float32(math.MaxFloat32)
			for other := 0; other < k; other++ {
				if other == c || centroids[other] == nil || into[other] != other || len(groups[other]) == 0 {
					continue
				}
				if d := CosineDistance(centroids[c], centroids[other]); d < nearD {
					near, nearD = other, d
				}
			}
			// Only clusters that overlap are candidates: their centres are
			// closer than their members are spread. A tight group next to a
			// loose cloud of strays is left alone.
			if near < 0 || float64(nearD) > 0.5*(within(work, groups[c], centroids[c])+within(work, groups[near], centroids[near])) {
				continue
			}
			pair := make([][]float32, 0, len(groups[c])+len(groups[near]))
			halves := make([]int, 0, cap(pair))
			for _, i := range groups[c] {
				pair, halves = append(pair, work[i]), append(halves, 0)
			}
			for _, i := range groups[near] {
				pair, halves = append(pair, work[i]), append(halves, 1)
			}
			if spread(pair) >= 1e-6 && silhouette(pair, halves, 2, samplePoints(len(pair), 200, o.Seed)) >= splitSilhouette {
				continue
			}
			into[c] = near
			groups[near] = append(groups[near], groups[c]...)
			groups[c] = nil
			changed = true
		}
		if !changed {
			break
		}
		// Renumber without gaps.
		next := 0
		renumber := make([]int, k)
		for c := 0; c < k; c++ {
			if into[c] == c {
				renumber[c] = next
				next++
			}
		}
		for i, l := range labels {
			labels[i] = renumber[into[l]]
		}
		k = next
	}
	return k
}

// within is the mean cosine distance of a group's members to a centre.
func within(vectors [][]float32, group []int, centre []float32) float64 {
	if len(group) == 0 {
		return 0
	}
	var sum float64
	for _, i := range group {
		sum += float64(CosineDistance(vectors[i], centre))
	}
	return sum / float64(len(group))
}

// serve turns a partition into published clusters: the serving radius of
// each, the members inside it, the dissolution of what is left smaller
// than minMembers, and one more chance for every outlier to join a
// surviving cluster under the serving rule. assignment receives the index
// of each input's cluster in the returned order (largest first).
func serve(vectors [][]float32, labels []int, centroids [][]float32, minMembers int, assignment []int) []Cluster {
	k := len(centroids)
	groups := make([][]int, k)
	for i, l := range labels {
		groups[l] = append(groups[l], i)
	}
	type candidate struct {
		Cluster
		alive bool
	}
	cands := make([]candidate, k)
	for c := range cands {
		if len(groups[c]) < minMembers || centroids[c] == nil {
			continue
		}
		kept := core(vectors, groups[c], centroids[c])
		centre := means(vectors, relabel(len(vectors), kept), 1)[0]
		if len(kept) < minMembers || centre == nil {
			continue
		}
		radius := Radius(vectors, kept)
		if radius > maxSpread*radiusSlack {
			continue
		}
		cands[c] = candidate{Cluster{Centroid: centre, Radius: radius}, true}
	}
	place := func() {
		for c := range cands {
			cands[c].Members = cands[c].Members[:0]
		}
		for i, v := range vectors {
			assignment[i] = -1
			bestC, bestD := -1, float32(math.MaxFloat32)
			for c := range cands {
				if !cands[c].alive {
					continue
				}
				if d := CosineDistance(v, cands[c].Centroid); d < bestD {
					bestC, bestD = c, d
				}
			}
			// The serving rule: the nearest centroid, only within its
			// radius, with no fallback to a farther topic.
			if bestC >= 0 && bestD <= cands[bestC].Radius {
				assignment[i] = bestC
				cands[bestC].Members = append(cands[bestC].Members, i)
			}
		}
	}
	// A cluster trimmed below the floor dissolves, which may free members
	// for a neighbour; and a radius measured on a partition that k-means
	// padded with far points is too wide, so it is measured again on the
	// members it kept. Repeat until neither changes (bounded).
	for round := 0; round <= k+4; round++ {
		place()
		changed := false
		for c := range cands {
			if !cands[c].alive {
				continue
			}
			if len(cands[c].Members) < minMembers {
				cands[c].alive, changed = false, true
				continue
			}
			if r := Radius(vectors, cands[c].Members); r < cands[c].Radius*0.98 {
				cands[c].Radius, changed = r, true
			}
		}
		if !changed {
			break
		}
	}
	order := []int{}
	for c := range cands {
		if cands[c].alive {
			order = append(order, c)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		if la, lb := len(cands[order[a]].Members), len(cands[order[b]].Members); la != lb {
			return la > lb
		}
		return order[a] < order[b]
	})
	index := make(map[int]int, len(order))
	out := make([]Cluster, len(order))
	for pos, c := range order {
		index[c] = pos
		cl := cands[c].Cluster
		members := append([]int(nil), cl.Members...)
		sort.SliceStable(members, func(a, b int) bool {
			return CosineDistance(vectors[members[a]], cl.Centroid) < CosineDistance(vectors[members[b]], cl.Centroid)
		})
		out[pos] = Cluster{Members: members, Centroid: cl.Centroid, Radius: cl.Radius}
	}
	for i, c := range assignment {
		if c >= 0 {
			assignment[i] = index[c]
		}
	}
	return out
}

// core drops from a k-means group the points k-means padded it with:
// those farther from the centroid than the upper fence of the group's own
// distances (third quartile plus one and a half interquartile ranges, the
// usual rule for an outlier). k-means puts every point in some group, so a
// stray point would otherwise widen the radius of the topic it landed in.
func core(vectors [][]float32, group []int, centroid []float32) []int {
	dists := make([]float64, len(group))
	for i, m := range group {
		dists[i] = float64(CosineDistance(vectors[m], centroid))
	}
	sorted := append([]float64(nil), dists...)
	sort.Float64s(sorted)
	q1, q3 := sorted[len(sorted)/4], sorted[(3*len(sorted))/4]
	fence := math.Max(q3+1.5*(q3-q1), minRadius)
	kept := make([]int, 0, len(group))
	for i, m := range group {
		if dists[i] <= fence {
			kept = append(kept, m)
		}
	}
	return kept
}

// relabel marks the listed points 0 and every other point -1, the shape
// means reads.
func relabel(n int, members []int) []int {
	labels := make([]int, n)
	for i := range labels {
		labels[i] = -1
	}
	for _, m := range members {
		labels[m] = 0
	}
	return labels
}

// Radius is the serving radius of a set of unit vectors: the 95th
// percentile of each member's cosine distance to the mean direction of the
// others (leave-one-out), widened by a fixed slack and floored.
func Radius(vectors [][]float32, members []int) float32 {
	if len(members) == 0 {
		return minRadius
	}
	d := len(vectors[members[0]])
	sum := make([]float64, d)
	for _, m := range members {
		for j, x := range vectors[m] {
			sum[j] += float64(x)
		}
	}
	dists := make([]float64, 0, len(members))
	for _, m := range members {
		var num, norm float64
		for j, x := range vectors[m] {
			rest := sum[j] - float64(x)
			num += float64(x) * rest
			norm += rest * rest
		}
		if norm <= 0 {
			dists = append(dists, 0)
			continue
		}
		dists = append(dists, math.Max(0, 1-num/math.Sqrt(norm)))
	}
	sort.Float64s(dists)
	p := dists[int(math.Ceil(0.95*float64(len(dists))))-1]
	return float32(math.Max(p*radiusSlack, minRadius))
}

// Nearest is the serving rule for one unit vector against published
// clusters: the index of the nearest centroid when the vector is within
// that cluster's radius, else -1; with the distance to the nearest
// centroid and to the runner-up (-1 when there is none).
func Nearest(v []float32, clusters []Cluster) (index int, distance, runnerUp float32) {
	index, distance, runnerUp = -1, -1, -1
	best := -1
	for c := range clusters {
		d := CosineDistance(v, clusters[c].Centroid)
		switch {
		case best < 0 || d < distance:
			if best >= 0 {
				runnerUp = distance
			}
			best, distance = c, d
		case runnerUp < 0 || d < runnerUp:
			runnerUp = d
		}
	}
	if best >= 0 && distance <= clusters[best].Radius {
		index = best
	}
	return index, distance, runnerUp
}

// candidates lists the values of k a fit tries: every value up to 12, then
// a geometric grid up to kmax (at most 20 runs however large the cohort).
func candidates(kmax int) []int {
	out := []int{}
	for k := 2; k <= kmax && k <= 12; k++ {
		out = append(out, k)
	}
	for k := 14.0; int(k) <= kmax; k *= 1.2 {
		if v := int(k); v > out[len(out)-1] {
			out = append(out, v)
		}
	}
	if len(out) > 0 && out[len(out)-1] != kmax && kmax > 12 {
		out = append(out, kmax)
	}
	return out
}

// project reduces unit vectors to dims by a seeded Gaussian random
// projection (distances between points are preserved closely enough to
// choose k), and returns unit copies when they are already that narrow.
func project(vectors [][]float32, dims int, seed uint64) [][]float32 {
	n := len(vectors)
	out := make([][]float32, n)
	d := len(vectors[0])
	if d <= dims {
		for i, v := range vectors {
			c := append([]float32(nil), v...)
			Normalize(c)
			out[i] = c
		}
		return out
	}
	rng := rand.New(rand.NewPCG(seed, 0x70706a)) // #nosec G404 -- seeded PCG for a reproducible fit (same topics on every replica), not a secret
	matrix := make([][]float32, dims)
	for r := range matrix {
		row := make([]float32, d)
		for j := range row {
			row[j] = float32(rng.NormFloat64())
		}
		matrix[r] = row
	}
	for i, v := range vectors {
		p := make([]float32, dims)
		for r := range matrix {
			p[r] = dot(matrix[r], v)
		}
		if !Normalize(p) {
			p[0] = 1
		}
		out[i] = p
	}
	return out
}

// spread is the mean cosine distance of the points to their common mean
// direction: near zero when the cohort is one point repeated.
func spread(vectors [][]float32) float64 {
	labels := make([]int, len(vectors))
	c := means(vectors, labels, 1)[0]
	if c == nil {
		return 1
	}
	var sum float64
	for _, v := range vectors {
		sum += float64(CosineDistance(v, c))
	}
	return sum / float64(len(vectors))
}

func samplePoints(n, limit int, seed uint64) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	if n <= limit {
		return idx
	}
	rng := rand.New(rand.NewPCG(seed, 0x5a4d)) // #nosec G404 -- seeded PCG for a reproducible fit (same topics on every replica), not a secret
	rng.Shuffle(n, func(a, b int) { idx[a], idx[b] = idx[b], idx[a] })
	idx = idx[:limit]
	sort.Ints(idx)
	return idx
}

// kmeans is spherical k-means with k-means++ seeding: points and centroids
// are unit vectors and the similarity is their dot product.
func kmeans(vectors [][]float32, k, iterations int, seed uint64) []int {
	n := len(vectors)
	rng := rand.New(rand.NewPCG(seed, 0x6b6d)) // #nosec G404 -- seeded PCG for a reproducible fit (same topics on every replica), not a secret
	centroids := make([][]float32, 0, k)
	centroids = append(centroids, vectors[rng.IntN(n)])
	closest := make([]float64, n)
	for i := range closest {
		closest[i] = math.MaxFloat64
	}
	for len(centroids) < k {
		last := centroids[len(centroids)-1]
		var total float64
		for i, v := range vectors {
			d := float64(CosineDistance(v, last))
			if d = d * d; d < closest[i] {
				closest[i] = d
			}
			total += closest[i]
		}
		next := n - 1
		if total > 0 {
			target := rng.Float64() * total
			for i, c := range closest {
				if target -= c; target <= 0 {
					next = i
					break
				}
			}
		} else {
			next = rng.IntN(n)
		}
		centroids = append(centroids, vectors[next])
	}
	labels := make([]int, n)
	for i := range labels {
		labels[i] = -1
	}
	for it := 0; it < iterations; it++ {
		changed := false
		for i, v := range vectors {
			if c := nearest(v, centroids); c != labels[i] {
				labels[i], changed = c, true
			}
		}
		if !changed {
			break
		}
		next := means(vectors, labels, k)
		for c := range next {
			if next[c] == nil {
				// An emptied cluster restarts on the point farthest from
				// its own centroid, the usual repair.
				far, farD := 0, float32(-1)
				for i, v := range vectors {
					if d := CosineDistance(v, centroids[labels[i]]); d > farD {
						far, farD = i, d
					}
				}
				next[c] = vectors[far]
			}
		}
		centroids = next
	}
	return labels
}

func nearest(v []float32, centroids [][]float32) int {
	best, bestS := 0, float32(-2)
	for c, m := range centroids {
		if m == nil {
			continue
		}
		if s := dot(v, m); s > bestS {
			best, bestS = c, s
		}
	}
	return best
}

// means are the unit mean directions of each label's vectors; nil for a
// label with no vector or no direction.
func means(vectors [][]float32, labels []int, k int) [][]float32 {
	d := len(vectors[0])
	sums := make([][]float64, k)
	for i, v := range vectors {
		l := labels[i]
		if l < 0 {
			continue
		}
		if sums[l] == nil {
			sums[l] = make([]float64, d)
		}
		s := sums[l]
		for j, x := range v {
			s[j] += float64(x)
		}
	}
	out := make([][]float32, k)
	for c, s := range sums {
		if s == nil {
			continue
		}
		m := make([]float32, d)
		for j, x := range s {
			m[j] = float32(x)
		}
		if Normalize(m) {
			out[c] = m
		}
	}
	return out
}

// silhouette is the mean silhouette of the sampled points under cosine
// distance, each scored against the other sampled points only.
func silhouette(vectors [][]float32, labels []int, k int, sample []int) float64 {
	if len(sample) < 2 {
		return 0
	}
	sums := make([]float64, k)
	counts := make([]int, k)
	for _, j := range sample {
		counts[labels[j]]++
	}
	var total float64
	var scored int
	for _, i := range sample {
		for c := range sums {
			sums[c] = 0
		}
		for _, j := range sample {
			if i != j {
				sums[labels[j]] += float64(CosineDistance(vectors[i], vectors[j]))
			}
		}
		own := labels[i]
		if counts[own] < 2 {
			// A point alone in its cluster scores zero, by definition.
			scored++
			continue
		}
		a := sums[own] / float64(counts[own]-1)
		b := math.MaxFloat64
		for c := range sums {
			if c != own && counts[c] > 0 {
				if m := sums[c] / float64(counts[c]); m < b {
					b = m
				}
			}
		}
		if b == math.MaxFloat64 {
			scored++
			continue
		}
		if m := math.Max(a, b); m > 0 {
			total += (b - a) / m
		}
		scored++
	}
	return total / float64(scored)
}
