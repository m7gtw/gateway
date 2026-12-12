package cachebackend

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"
)

// Shared chat answer cache. The semantic cache keeps its
// entries in PostgreSQL. With distributed_semantic_cache they live in the
// configured Redis instead: replicas that share the namespace and content
// key share hits, and the database carries no cache reads or writes.
//
// Redis has no similarity search without a module, so every bucket keeps a
// list next to its entries: per stored question one sealed record with its
// hash, expiry and an int8 copy of its unit vector together with the norm of
// the rounding error. A lookup reads that list (one LRANGE), bounds every
// candidate's similarity from above, and re-scores the best few against the
// float32 vector sealed in their entries (one pipelined read). An entry is
// served only when that exact score reaches the threshold, as in
// PostgreSQL; the int8 copy only decides which entries to read. It is four
// times smaller than float32 (measured: 0.79 MB against 3.1 MB for 500
// vectors of 1,536 dimensions), which keeps a full bucket under 1 MiB.
//
// A store appends its record with RPUSH and trims the list with LTRIM in one
// script, so concurrent writers on a busy bucket never conflict or retry.

const (
	// SemanticMaxBody is the largest answer stored, as in PostgreSQL.
	SemanticMaxBody = 256 << 10
	// SemanticMaxDims bounds a stored vector.
	SemanticMaxDims = 8192
	// SemanticBucketMax is how many questions of one bucket are compared
	// by meaning: the newest ones, as in PostgreSQL.
	SemanticBucketMax = 500
	// SemanticMaxTTL is the longest alias TTL (semantic_cache.ttl).
	SemanticMaxTTL = 24 * time.Hour

	semanticRescoreMax  = 8 // entries read to re-score one lookup
	semanticTokenSize   = 32
	semanticProviderMax = 128
	// SemanticOriginMax bounds what an entry keeps about the call that
	// produced its answer.
	SemanticOriginMax = 1024
	// semanticWireLimit bounds every reply read back: one entry (at most
	// ~295 KB) or one bucket list. The list budget leaves room for the
	// per-element RESP framing.
	semanticWireLimit   = 1 << 20
	semanticListBudget  = semanticWireLimit - 16<<10
	semanticRecordFrame = 16 // RESP bulk header and trailer per element
	semanticListMax     = SemanticBucketMax + 8
)

var (
	// ErrSemanticBounds reports an answer the shared cache does not hold
	// (body, vector, provider or TTL outside the bounds). Nothing is wrong
	// with the backend.
	ErrSemanticBounds = errors.New("semantic cache entry outside its bounds")
	// ErrSemanticUnreadable reports one key the cache cannot read (a reply
	// past the frame bounds, a key of another type): a miss for that
	// bucket, not a reason to stop using the backend.
	ErrSemanticUnreadable = errors.New("semantic cache key unreadable")
)

// SemanticKV is the storage the shared chat cache needs. The Redis
// implementation runs each call under the backend's deadline and admission;
// tests supply an in-memory one.
type SemanticKV interface {
	// Generations returns the value of each key, first setting a missing
	// key to its candidate, in one atomic step. ttl 0 keeps them forever.
	// An empty candidate only reads: a missing key stays missing and is
	// returned as "".
	Generations(ctx context.Context, keys, candidates []string, ttl time.Duration) ([]string, error)
	// Rotate replaces a generation.
	Rotate(ctx context.Context, key, value string) error
	// Get returns a value, or found false when the key is absent.
	Get(ctx context.Context, key string) (value []byte, found bool, err error)
	// GetMany reads several values in one round trip; a missing one is nil.
	GetMany(ctx context.Context, keys []string) ([][]byte, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Append adds value at the end of the list at key, keeps its newest
	// keep elements and extends its TTL to at least ttl, atomically.
	Append(ctx context.Context, key string, value []byte, keep int, ttl time.Duration) error
	// List returns every element of the list at key, oldest first.
	List(ctx context.Context, key string) ([][]byte, error)
}

// Semantic stores sealed chat answers and their bucket lists. It never
// authenticates a caller: the gateway authorizes the request first and the
// bucket digest carries the caller's scope.
type Semantic struct {
	kv        SemanticKV
	namespace string
	digestKey []byte
	nameKey   []byte
	valueKey  []byte
	now       func() time.Time
}

// NewSemantic derives the bucket, name and sealing keys from the 32-byte
// cache content key (cache_backend.key_env), with labels distinct from the
// exact cache's. now is the clock for expiry; nil uses time.Now.
func NewSemantic(kv SemanticKV, namespace string, contentKey []byte, now func() time.Time) (*Semantic, error) {
	if len(contentKey) != 32 || namespace == "" || kv == nil {
		return nil, fmt.Errorf("%w: semantic cache needs a namespace and a 32-byte content key", ErrUnavailable)
	}
	derive := func(label string) []byte {
		h := hmac.New(sha256.New, contentKey)
		_, _ = h.Write([]byte(label))
		return h.Sum(nil)
	}
	if now == nil {
		now = time.Now
	}
	return &Semantic{kv: kv, namespace: namespace, digestKey: derive("m7gtw/semantic-cache/bucket/v1"), nameKey: derive("m7gtw/semantic-cache/name/v1"), valueKey: derive("m7gtw/semantic-cache/value/v1"), now: now}, nil
}

// DigestKey keys the gateway's bucket and question digests. Every replica
// derives the same one from the shared content key; without that, buckets
// computed by two replicas would never match.
func (s *Semantic) DigestKey() []byte { return append([]byte(nil), s.digestKey...) }

// SemanticGeneration is the generations a lookup captured. Entries are
// named under it, so a purge (a new generation) makes every older entry
// unreachable, and a write that started before the purge lands where no
// later lookup reads. group is the generation of the request's cache group:
// empty outside a group and for a group that was never purged.
type SemanticGeneration struct{ global, alias, group string }

// SemanticEntry is one answer to store.
type SemanticEntry struct {
	Bucket, TextHash [32]byte
	Vector           []float32 // nil for exact-only policies
	Body             []byte
	Provider         string
	// Origin is what the caller keeps about the provider call that produced
	// the answer (its usage, cost and latency), opaque here and sealed with
	// the answer; empty when the caller keeps none.
	Origin []byte
	TTL    time.Duration
}

// SemanticHit is a stored answer that matched.
type SemanticHit struct {
	Body     []byte
	Provider string
	// Origin is the entry's Origin; nil for an entry stored without one.
	Origin []byte
	Score  float64
	Exact  bool
}

func digest(key []byte, parts ...[]byte) [32]byte {
	h := hmac.New(sha256.New, key)
	var size [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write(part)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (s *Semantic) name(kind string, parts ...[]byte) string {
	sum := digest(s.nameKey, append([][]byte{[]byte(kind)}, parts...)...)
	return s.namespace + ":sc:" + kind + ":" + hex.EncodeToString(sum[:])
}

func (s *Semantic) globalKey() string { return s.namespace + ":sc:epoch" }
func (s *Semantic) aliasKey(alias string) string {
	return s.name("alias", []byte(alias))
}
func (s *Semantic) groupKey(group [32]byte) string {
	return s.name("group", group[:])
}

// generations are the name parts a generation contributes. A group's is
// added only once that group was purged, so every other entry keeps the
// name it has without groups.
func (g SemanticGeneration) generations() [][]byte {
	parts := [][]byte{[]byte(g.global), []byte(g.alias)}
	if g.group != "" {
		parts = append(parts, []byte(g.group))
	}
	return parts
}

func (s *Semantic) entryKey(g SemanticGeneration, bucket, textHash [32]byte) string {
	return s.name("e", append(g.generations(), bucket[:], textHash[:])...)
}

// indexKey names the list of one bucket for vectors of dims dimensions. An
// embeddings alias that falls back across providers can produce two sizes
// for one bucket; each size gets its own list, so the trim computed for it
// always holds and a list never outgrows one read.
func (s *Semantic) indexKey(g SemanticGeneration, bucket [32]byte, dims int) string {
	return s.name("i", append(g.generations(), bucket[:], []byte(strconv.Itoa(dims)))...)
}

// aead seals the values of one key name under a subkey of that name, so
// the random 96-bit nonces of one long-lived content key never accumulate
// across the whole cache: a name is written at most once per store.
func (s *Semantic) aead(name string) cipher.AEAD {
	key := digest(s.valueKey, []byte(name))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic("aes key size") // a 32-byte key never fails
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		panic("gcm")
	}
	return box
}

func (s *Semantic) seal(name string, plain []byte) ([]byte, error) {
	return sealWith(s.aead(name), name, plain)
}

func sealWith(box cipher.AEAD, name string, plain []byte) ([]byte, error) {
	nonce := make([]byte, box.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, ErrUnavailable
	}
	return box.Seal(nonce, nonce, plain, []byte(name)), nil
}

func (s *Semantic) open(name string, sealed []byte) ([]byte, bool) {
	return openWith(s.aead(name), name, sealed)
}

func openWith(box cipher.AEAD, name string, sealed []byte) ([]byte, bool) {
	n := box.NonceSize()
	if len(sealed) < n+box.Overhead() {
		return nil, false
	}
	plain, err := box.Open(nil, sealed[:n], sealed[n:], []byte(name))
	return plain, err == nil
}

func newToken() (string, error) {
	var b [semanticTokenSize / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrUnavailable
	}
	return hex.EncodeToString(b[:]), nil
}

// Begin reads (or creates) the global and the alias generation. It is the
// first operation of every lookup: when it fails, the caller skips the
// cache for this request without spending an embedding.
func (s *Semantic) Begin(ctx context.Context, alias string) (SemanticGeneration, error) {
	return s.begin(ctx, alias, nil)
}

// BeginGroup is Begin for a request in a cache group, named by its digest.
// The group's generation is read in the same round trip and never created:
// it exists only after PurgeGroup, so the names a client chooses leave no
// key behind.
func (s *Semantic) BeginGroup(ctx context.Context, alias string, group [32]byte) (SemanticGeneration, error) {
	return s.begin(ctx, alias, &group)
}

func (s *Semantic) begin(ctx context.Context, alias string, group *[32]byte) (SemanticGeneration, error) {
	a, err := newToken()
	if err != nil {
		return SemanticGeneration{}, err
	}
	b, err := newToken()
	if err != nil {
		return SemanticGeneration{}, err
	}
	keys, candidates := []string{s.globalKey(), s.aliasKey(alias)}, []string{a, b}
	if group != nil {
		keys, candidates = append(keys, s.groupKey(*group)), append(candidates, "")
	}
	values, err := s.kv.Generations(ctx, keys, candidates, 0)
	if err != nil {
		return SemanticGeneration{}, err
	}
	if len(values) != len(keys) || values[0] == "" || values[1] == "" || len(values[0]) > 64 || len(values[1]) > 64 {
		return SemanticGeneration{}, fmt.Errorf("%w: invalid semantic cache generation", ErrUnavailable)
	}
	g := SemanticGeneration{global: values[0], alias: values[1]}
	if group != nil {
		if len(values[2]) > 64 {
			return SemanticGeneration{}, fmt.Errorf("%w: invalid semantic cache generation", ErrUnavailable)
		}
		g.group = values[2]
	}
	return g, nil
}

// PurgeGroup starts a new generation for one cache group, on every alias.
// As with Purge, old entries are not deleted: nothing can name them any
// more and they expire with their TTL. The generation is kept, one small
// key per group an administrator purged.
func (s *Semantic) PurgeGroup(ctx context.Context, group [32]byte) error {
	token, err := newToken()
	if err != nil {
		return err
	}
	return s.kv.Rotate(ctx, s.groupKey(group), token)
}

// Purge starts a new generation for one alias, or for every alias when
// alias is empty. Old entries are not deleted: nothing can name them any
// more and they expire with their TTL.
func (s *Semantic) Purge(ctx context.Context, alias string) error {
	token, err := newToken()
	if err != nil {
		return err
	}
	key := s.globalKey()
	if alias != "" {
		key = s.aliasKey(alias)
	}
	return s.kv.Rotate(ctx, key, token)
}

// Validate proves every primitive the shared chat cache uses on keys of
// its own that expire within a second: replicas validating together never
// see each other's probe, and live entries and generations are untouched.
func (s *Semantic) Validate(ctx context.Context) error {
	token, err := newToken()
	if err != nil {
		return err
	}
	probe := s.namespace + ":sc:probe:" + token
	got, err := s.kv.Generations(ctx, []string{probe + ":gen"}, []string{token}, time.Second)
	if err != nil {
		return err
	}
	if len(got) != 1 || got[0] != token {
		return fmt.Errorf("%w: semantic cache generation check", ErrUnavailable)
	}
	value := []byte("m7gtw-semantic-probe-v1:" + token)
	if err := s.kv.Set(ctx, probe, value, time.Second); err != nil {
		return err
	}
	read, err := s.kv.GetMany(ctx, []string{probe, probe + ":missing"})
	if err != nil {
		return err
	}
	if len(read) != 2 || !hmac.Equal(read[0], value) || read[1] != nil {
		return fmt.Errorf("%w: semantic cache read-back check", ErrUnavailable)
	}
	if err := s.kv.Append(ctx, probe+":list", value, 1, time.Second); err != nil {
		return err
	}
	list, err := s.kv.List(ctx, probe+":list")
	if err != nil {
		return err
	}
	if len(list) != 1 || !hmac.Equal(list[0], value) {
		return fmt.Errorf("%w: semantic cache list check", ErrUnavailable)
	}
	return nil
}

// --- entries ---

// An entry is written in one of two layouts, named by its first byte. Layout
// 1 ends with the answer; layout 2 puts the length-prefixed origin before
// it. An entry without an origin is still written as layout 1, byte for
// byte what earlier releases wrote and still read, so only entries that
// carry an origin are a miss for a replica that does not know layout 2.
const (
	entryLayoutPlain  = 1
	entryLayoutOrigin = 2
)

func encodeEntry(e SemanticEntry, expires int64) []byte {
	out := make([]byte, 0, 1+64+8+2+len(e.Provider)+2+4*len(e.Vector)+2+len(e.Origin)+len(e.Body))
	if len(e.Origin) > 0 {
		out = append(out, entryLayoutOrigin)
	} else {
		out = append(out, entryLayoutPlain)
	}
	out = append(out, e.Bucket[:]...)
	out = append(out, e.TextHash[:]...)
	out = binary.BigEndian.AppendUint64(out, uint64(expires))         // #nosec G115 -- a future Unix time in nanoseconds
	out = binary.BigEndian.AppendUint16(out, uint16(len(e.Provider))) // #nosec G115 -- Store refuses providers over 128 bytes
	out = append(out, e.Provider...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(e.Vector))) // #nosec G115 -- Store refuses vectors over SemanticMaxDims
	for _, v := range e.Vector {
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(v))
	}
	if len(e.Origin) > 0 {
		out = binary.BigEndian.AppendUint16(out, uint16(len(e.Origin))) // #nosec G115 -- Store refuses origins over SemanticOriginMax
		out = append(out, e.Origin...)
	}
	return append(out, e.Body...)
}

type decodedEntry struct {
	bucket, textHash [32]byte
	expires          int64
	provider         string
	vector           []float32
	origin           []byte
	body             []byte
}

func decodeEntry(p []byte) (decodedEntry, bool) {
	var d decodedEntry
	if len(p) < 1+64+8+2 || p[0] != entryLayoutPlain && p[0] != entryLayoutOrigin {
		return d, false
	}
	layout := p[0]
	copy(d.bucket[:], p[1:33])
	copy(d.textHash[:], p[33:65])
	d.expires = int64(binary.BigEndian.Uint64(p[65:73])) // #nosec G115 -- written by Store; an overflow only reads as expired
	p = p[73:]
	n := int(binary.BigEndian.Uint16(p))
	p = p[2:]
	if n > semanticProviderMax || len(p) < n+2 {
		return d, false
	}
	d.provider = string(p[:n])
	p = p[n:]
	dims := int(binary.BigEndian.Uint16(p))
	p = p[2:]
	if dims > SemanticMaxDims || len(p) < 4*dims {
		return d, false
	}
	if dims > 0 {
		d.vector = make([]float32, dims)
		for i := range d.vector {
			d.vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(p[4*i:]))
		}
	}
	p = p[4*dims:]
	if layout == entryLayoutOrigin {
		if len(p) < 2 {
			return d, false
		}
		n := int(binary.BigEndian.Uint16(p))
		p = p[2:]
		if n == 0 || n > SemanticOriginMax || len(p) < n {
			return d, false
		}
		d.origin = p[:n]
		p = p[n:]
	}
	if len(p) > SemanticMaxBody {
		return d, false
	}
	d.body = p // p is a fresh plaintext owned by this entry
	return d, true
}

// openEntry authenticates and checks one entry read under key.
func (s *Semantic) openEntry(key string, raw []byte, bucket, textHash [32]byte) (decodedEntry, bool) {
	if raw == nil {
		return decodedEntry{}, false
	}
	plain, ok := s.open(key, raw)
	if !ok {
		return decodedEntry{}, false
	}
	d, ok := decodeEntry(plain)
	// The name already binds bucket and question through the AEAD; both are
	// checked again so a decoding fault can never serve another bucket.
	if !ok || d.bucket != bucket || d.textHash != textHash || s.now().UnixNano() >= d.expires {
		return decodedEntry{}, false
	}
	return d, true
}

// Exact returns the live answer to the same question in the bucket.
func (s *Semantic) Exact(ctx context.Context, g SemanticGeneration, bucket, textHash [32]byte) (SemanticHit, bool, error) {
	key := s.entryKey(g, bucket, textHash)
	raw, found, err := s.kv.Get(ctx, key)
	if err != nil || !found {
		return SemanticHit{}, false, err
	}
	d, ok := s.openEntry(key, raw, bucket, textHash)
	if !ok {
		return SemanticHit{}, false, nil
	}
	return SemanticHit{Body: d.body, Provider: d.provider, Origin: d.origin, Score: 1, Exact: true}, true, nil
}

// Nearest returns the most similar live answer whose cosine similarity with
// the unit vector reaches threshold, among the newest SemanticBucketMax
// questions of the bucket.
func (s *Semantic) Nearest(ctx context.Context, g SemanticGeneration, bucket [32]byte, vector []float32, threshold float64) (SemanticHit, bool, error) {
	index := s.indexKey(g, bucket, len(vector))
	elements, err := s.kv.List(ctx, index)
	if err != nil || len(elements) == 0 {
		return SemanticHit{}, false, err
	}
	now := s.now().UnixNano()
	qnorm := 0.0
	for _, v := range vector {
		qnorm += float64(v) * float64(v)
	}
	qnorm = math.Sqrt(qnorm)
	type candidate struct {
		textHash [32]byte
		upper    float64
	}
	var candidates []candidate
	seen := map[[32]byte]bool{}
	box := s.aead(index) // one subkey for the whole list
	// Newest first, so equal bounds prefer the newest answer and a repeated
	// question is ranked once.
	for i := len(elements) - 1; i >= 0 && len(elements)-i <= semanticListMax; i-- {
		plain, ok := openWith(box, index, elements[i])
		if !ok {
			continue // one forged or stale record does not hide the others
		}
		r, ok := decodeRecord(plain)
		if !ok || seen[r.textHash] || now >= r.expires || len(r.values) != len(vector) {
			continue
		}
		seen[r.textHash] = true
		approx := 0.0
		for j, q := range r.values {
			approx += float64(vector[j]) * float64(int8(q)) // #nosec G115 -- the stored byte is an int8 quantum
		}
		// |q·v - q·v'| <= |q| |v - v'|: the bound never ranks a matching
		// entry below the threshold.
		upper := approx*float64(r.scale) + qnorm*float64(r.residual) + 1e-6
		if upper >= threshold {
			candidates = append(candidates, candidate{r.textHash, upper})
		}
	}
	if len(candidates) == 0 {
		return SemanticHit{}, false, nil
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].upper > candidates[j].upper })
	candidates = candidates[:min(len(candidates), semanticRescoreMax)]
	keys := make([]string, len(candidates))
	for i, c := range candidates {
		keys[i] = s.entryKey(g, bucket, c.textHash)
	}
	values, err := s.kv.GetMany(ctx, keys)
	if err != nil {
		return SemanticHit{}, false, err
	}
	var best SemanticHit
	bestScore := math.Inf(-1)
	for i, c := range candidates {
		if i >= len(values) {
			break
		}
		d, ok := s.openEntry(keys[i], values[i], bucket, c.textHash)
		if !ok || len(d.vector) != len(vector) {
			continue
		}
		score := 0.0
		for j, v := range d.vector {
			score += float64(v) * float64(vector[j])
		}
		if score >= threshold && score > bestScore {
			best, bestScore = SemanticHit{Body: d.body, Provider: d.provider, Origin: d.origin, Score: score}, score
		}
	}
	return best, bestScore >= threshold, nil
}

// --- bucket list ---

// semanticRecord is one decoded list record; values aliases the plaintext.
type semanticRecord struct {
	textHash [32]byte
	expires  int64 // Unix nanoseconds
	scale    float32
	residual float32
	values   []byte // int8 values
}

func quantize(v []float32) (values []int8, scale, residual float32) {
	maxAbs := 0.0
	for _, x := range v {
		maxAbs = math.Max(maxAbs, math.Abs(float64(x)))
	}
	values = make([]int8, len(v))
	if maxAbs > 0 {
		scale = float32(maxAbs / 127)
	}
	sum := 0.0
	for i, x := range v {
		if scale > 0 {
			q := math.Round(float64(x) / float64(scale))
			values[i] = int8(math.Max(-127, math.Min(127, q)))
		}
		d := float64(x) - float64(scale)*float64(values[i])
		sum += d * d
	}
	// Rounded up so the stored float32 still bounds the true error.
	residual = float32(math.Sqrt(sum)*(1+1e-6) + 1e-7)
	return values, scale, residual
}

const recordHeader = 1 + 32 + 8 + 4 + 4 + 2

func encodeRecord(textHash [32]byte, expires int64, values []int8, scale, residual float32) []byte {
	out := make([]byte, 0, recordHeader+len(values))
	out = append(out, 1)
	out = append(out, textHash[:]...)
	out = binary.BigEndian.AppendUint64(out, uint64(expires)) // #nosec G115 -- a future Unix time in nanoseconds
	out = binary.BigEndian.AppendUint32(out, math.Float32bits(scale))
	out = binary.BigEndian.AppendUint32(out, math.Float32bits(residual))
	out = binary.BigEndian.AppendUint16(out, uint16(len(values))) // #nosec G115 -- at most SemanticMaxDims values
	for _, q := range values {
		out = append(out, byte(q)) // #nosec G115 -- int8 quantum stored as its byte
	}
	return out
}

func decodeRecord(p []byte) (semanticRecord, bool) {
	var r semanticRecord
	if len(p) < recordHeader || p[0] != 1 {
		return r, false
	}
	copy(r.textHash[:], p[1:33])
	r.expires = int64(binary.BigEndian.Uint64(p[33:41])) // #nosec G115 -- written by Store; an overflow only reads as expired
	r.scale = math.Float32frombits(binary.BigEndian.Uint32(p[41:45]))
	r.residual = math.Float32frombits(binary.BigEndian.Uint32(p[45:49]))
	dims := int(binary.BigEndian.Uint16(p[49:51]))
	if dims > SemanticMaxDims || len(p) != recordHeader+dims || !finite32(r.scale) || !finite32(r.residual) || r.scale < 0 || r.residual < 0 {
		return r, false
	}
	r.values = p[recordHeader:]
	return r, true
}

func finite32(f float32) bool { return !math.IsNaN(float64(f)) && !math.IsInf(float64(f), 0) }

// listKeep is how many records of dims dimensions one bucket list keeps:
// the newest SemanticBucketMax, fewer when they would not fit the budget
// one read is allowed (3,072 dimensions keep 325).
func listKeep(dims int) int {
	size := 12 + 16 + recordHeader + dims + semanticRecordFrame // nonce, tag, record, RESP framing
	return max(1, min(SemanticBucketMax, semanticListBudget/size))
}

// Store writes the entry, then appends its question to the bucket list.
// The list keeps its newest records; an older question leaves it but stays
// reachable by an exact lookup until its TTL.
func (s *Semantic) Store(ctx context.Context, g SemanticGeneration, e SemanticEntry) error {
	if len(e.Body) > SemanticMaxBody || len(e.Provider) > semanticProviderMax || len(e.Origin) > SemanticOriginMax || len(e.Vector) > SemanticMaxDims || e.TTL <= 0 || e.TTL > SemanticMaxTTL || g.global == "" || g.alias == "" {
		return ErrSemanticBounds
	}
	expires := s.now().Add(e.TTL).UnixNano()
	key := s.entryKey(g, e.Bucket, e.TextHash)
	sealed, err := s.seal(key, encodeEntry(e, expires))
	if err != nil {
		return err
	}
	if err := s.kv.Set(ctx, key, sealed, e.TTL); err != nil {
		return err
	}
	if len(e.Vector) == 0 {
		return nil
	}
	values, scale, residual := quantize(e.Vector)
	index := s.indexKey(g, e.Bucket, len(e.Vector))
	record, err := s.seal(index, encodeRecord(e.TextHash, expires, values, scale, residual))
	if err != nil {
		return err
	}
	return s.kv.Append(ctx, index, record, listKeep(len(e.Vector)), e.TTL)
}
