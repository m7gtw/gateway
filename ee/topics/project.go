package topics

import (
	"math"
	"math/rand/v2"
	"sort"
)

// Project2D places unit vectors on a plane for the scatter view: their
// coordinates on the first two principal components of the cohort, scaled
// into [-1, 1]. The components come from seeded power iteration, so the
// picture of an unchanged cohort is the same after every fit. A cohort
// with fewer than two points, or with no spread, is placed at the origin.
func Project2D(vectors [][]float32, seed uint64) [][2]float32 {
	n := len(vectors)
	out := make([][2]float32, n)
	if n < 2 {
		return out
	}
	d := len(vectors[0])
	mean := make([]float64, d)
	for _, v := range vectors {
		for j, x := range v {
			mean[j] += float64(x)
		}
	}
	for j := range mean {
		mean[j] /= float64(n)
	}
	if seed == 0 {
		seed = DefaultSeed
	}
	rng := rand.New(rand.NewPCG(seed, 0x706361)) // #nosec G404 -- seeded PCG for a reproducible projection, not a secret
	var components [2][]float64
	for c := 0; c < 2; c++ {
		w := make([]float64, d)
		for j := range w {
			w[j] = rng.NormFloat64()
		}
		normalize64(w)
		scores := make([]float64, n)
		for it := 0; it < 40; it++ {
			// w ← Xᵀ(Xw), X being the centred cohort, deflated by the
			// component already found.
			for i, v := range vectors {
				var s float64
				for j, x := range v {
					s += (float64(x) - mean[j]) * w[j]
				}
				scores[i] = s
			}
			next := make([]float64, d)
			for i, v := range vectors {
				s := scores[i]
				if s == 0 {
					continue
				}
				for j, x := range v {
					next[j] += (float64(x) - mean[j]) * s
				}
			}
			if c == 1 {
				var p float64
				for j := range next {
					p += next[j] * components[0][j]
				}
				for j := range next {
					next[j] -= p * components[0][j]
				}
			}
			if !normalize64(next) {
				break
			}
			var delta float64
			for j := range next {
				delta += math.Abs(next[j] - w[j])
			}
			w = next
			if delta < 1e-7 {
				break
			}
		}
		// A fixed sign: the largest coordinate of the component is
		// positive, so a refit does not mirror the picture.
		big := 0
		for j := range w {
			if math.Abs(w[j]) > math.Abs(w[big]) {
				big = j
			}
		}
		if w[big] < 0 {
			for j := range w {
				w[j] = -w[j]
			}
		}
		components[c] = w
	}
	var limit float64
	raw := make([][2]float64, n)
	for i, v := range vectors {
		for c := 0; c < 2; c++ {
			var s float64
			for j, x := range v {
				s += (float64(x) - mean[j]) * components[c][j]
			}
			raw[i][c] = s
			limit = math.Max(limit, math.Abs(s))
		}
	}
	if limit == 0 || math.IsNaN(limit) {
		return out
	}
	for i := range raw {
		out[i] = [2]float32{float32(raw[i][0] / limit), float32(raw[i][1] / limit)}
	}
	return out
}

func normalize64(v []float64) bool {
	var sum float64
	for _, x := range v {
		sum += x * x
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return false
	}
	inv := 1 / math.Sqrt(sum)
	for i := range v {
		v[i] *= inv
	}
	return true
}

// Match keeps topic identities across a refit. previous maps each
// published topic to its member unit IDs; clusters are the new fit's
// members, by unit ID. The answer names, per new cluster, the previous
// topic it continues, or "" for a new topic.
//
// A cluster continues a topic when most of the topic's surviving members
// are in the cluster and most of the cluster's previously assigned members
// come from that topic: a majority both ways. After a split the larger
// part keeps the identity and the other is new; after a merge the merged
// cluster keeps the identity of the topic that gave it most members.
// Pairs are taken greedily by overlap, largest first, each topic and each
// cluster once.
func Match(previous map[string][]string, clusters [][]string) []string {
	out := make([]string, len(clusters))
	if len(previous) == 0 || len(clusters) == 0 {
		return out
	}
	owner := map[string]string{}
	for id, members := range previous {
		for _, u := range members {
			owner[u] = id
		}
	}
	present := map[string]int{}
	known := make([]int, len(clusters))
	type pair struct {
		cluster int
		topic   string
		shared  int
	}
	var pairs []pair
	for c, members := range clusters {
		counts := map[string]int{}
		for _, u := range members {
			if id, ok := owner[u]; ok {
				counts[id]++
				known[c]++
				present[id]++
			}
		}
		for id, shared := range counts {
			pairs = append(pairs, pair{c, id, shared})
		}
	}
	sort.Slice(pairs, func(a, b int) bool {
		if pairs[a].shared != pairs[b].shared {
			return pairs[a].shared > pairs[b].shared
		}
		if pairs[a].cluster != pairs[b].cluster {
			return pairs[a].cluster < pairs[b].cluster
		}
		return pairs[a].topic < pairs[b].topic
	})
	taken := map[string]bool{}
	for _, p := range pairs {
		if out[p.cluster] != "" || taken[p.topic] {
			continue
		}
		// present counts the topic's members that are in the new cohort
		// at all: members that left it (expired, out of the window) do not
		// vote against the continuation.
		if 2*p.shared > present[p.topic] && 2*p.shared > known[p.cluster] {
			out[p.cluster], taken[p.topic] = p.topic, true
		}
	}
	return out
}
