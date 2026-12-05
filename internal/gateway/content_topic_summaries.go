package gateway

import (
	"crypto/rand"
	"encoding/json"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The sealed text of a Topics summary. It is content under the
// content keys, like a captured record, and the content key rotation
// (gateway content rewrap) rewraps its rows with the captures: the format
// stays here, with the keys, while Topics itself is an Enterprise module
// (ee/topicsapi) that seals and opens a summary through its host.

// topicSummaryAAD binds a sealed summary to its unit and facet: it cannot
// be moved to another unit, team, organization or facet.
func topicSummaryAAD(r store.TopicSummary) []byte {
	meta, _ := json.Marshal([]string{r.TeamID, r.OrganizationID, r.UnitType, r.UnitID, r.Facet, strconv.Itoa(r.FacetVersion)})
	return append([]byte("gateway-topic-summary:v1\x00"), meta...)
}

// sealTopicSummary encrypts a summary's text like a captured record: a
// fresh data key for the text, wrapped by the content key, both bound to
// the row.
func sealTopicSummary(kek config.ContentKey, r *store.TopicSummary, text string) error {
	dek := make([]byte, 32)
	defer clear(dek)
	if _, err := rand.Read(dek); err != nil {
		return err
	}
	aad := topicSummaryAAD(*r)
	data, err := gcmFor(dek)
	if err != nil {
		return err
	}
	if r.Ciphertext, err = seal(data, []byte(text), aad); err != nil {
		return err
	}
	wrap, err := gcmFor(kek.Key)
	if err != nil {
		return err
	}
	if r.WrappedKey, err = seal(wrap, dek, append([]byte("dek\x00"+kek.Ref+"\x00"), aad...)); err != nil {
		return err
	}
	r.KeyRef = kek.Ref
	return nil
}

// openTopicSummary decrypts a summary's text with the content key it
// names; "" for a row that holds no text.
func openTopicSummary(keys []config.ContentKey, r store.TopicSummary) (string, error) {
	if len(r.Ciphertext) == 0 {
		return "", nil
	}
	for _, k := range keys {
		if k.Ref != r.KeyRef {
			continue
		}
		aad := topicSummaryAAD(r)
		wrap, err := gcmFor(k.Key)
		if err != nil {
			return "", err
		}
		dek, err := open(wrap, r.WrappedKey, append([]byte("dek\x00"+k.Ref+"\x00"), aad...))
		if err != nil {
			return "", err
		}
		defer clear(dek)
		data, err := gcmFor(dek)
		if err != nil {
			return "", err
		}
		plain, err := open(data, r.Ciphertext, aad)
		if err != nil {
			return "", err
		}
		return string(plain), nil
	}
	return "", errContentKeyMissing
}

// TopicSummaryRewrapTransform is ContentRewrapTransform for a summary's
// data key: the same key, wrapped under the current content key.
func TopicSummaryRewrapTransform(keys []config.ContentKey) store.TopicSummaryRewrapTransform {
	return func(r store.TopicSummary) ([]byte, error) {
		if len(keys) == 0 {
			return nil, store.ErrContentRewrapUnknownKey
		}
		if r.KeyRef == keys[0].Ref {
			return nil, errContentRewrapCurrent
		}
		var old *config.ContentKey
		for i := 1; i < len(keys); i++ {
			if keys[i].Ref == r.KeyRef {
				old = &keys[i]
			}
		}
		if old == nil {
			return nil, store.ErrContentRewrapUnknownKey
		}
		aad := topicSummaryAAD(r)
		unwrap, err := gcmFor(old.Key)
		if err != nil {
			return nil, err
		}
		dek, err := open(unwrap, r.WrappedKey, append([]byte("dek\x00"+old.Ref+"\x00"), aad...))
		if err != nil {
			return nil, err
		}
		defer clear(dek)
		if len(dek) != 32 {
			return nil, errContentUndecryptable
		}
		wrap, err := gcmFor(keys[0].Key)
		if err != nil {
			return nil, err
		}
		return seal(wrap, dek, append([]byte("dek\x00"+keys[0].Ref+"\x00"), aad...))
	}
}
