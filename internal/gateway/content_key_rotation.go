package gateway

import (
	"context"
	"errors"
	"fmt"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Content-key rotation. The content key wraps one data key per
// capture; rotating it rewraps those 60-byte data keys and never re-encrypts
// the content. keys is ContentEncryptionKeys: current first, then previous.

var errContentRewrapCurrent = errors.New("record is already wrapped by the current content key")

// ContentRewrapTransform authenticates a record's wrapped data key with the
// configured key it names and wraps the same data key under the current key,
// bound to the new reference. A record naming no configured key reports
// store.ErrContentRewrapUnknownKey; a wrap that does not authenticate (a
// wrong key with a colliding reference, a moved or altered record) reports an
// error and the record is left as it is.
func ContentRewrapTransform(keys []config.ContentKey) store.ContentRewrapTransform {
	return func(rec store.ContentCapture) ([]byte, error) {
		if len(keys) == 0 {
			return nil, store.ErrContentRewrapUnknownKey
		}
		if rec.KeyRef == keys[0].Ref {
			return nil, errContentRewrapCurrent
		}
		var old *config.ContentKey
		for i := 1; i < len(keys); i++ {
			if keys[i].Ref == rec.KeyRef {
				old = &keys[i]
			}
		}
		if old == nil {
			return nil, store.ErrContentRewrapUnknownKey
		}
		unwrap, err := gcmFor(old.Key)
		if err != nil {
			return nil, err
		}
		dek, err := open(unwrap, rec.WrappedKey, contentWrapAAD(rec))
		if err != nil {
			return nil, err
		}
		defer clear(dek)
		if len(dek) != 32 {
			return nil, errContentUndecryptable
		}
		next := rec
		next.KeyRef = keys[0].Ref
		wrap, err := gcmFor(keys[0].Key)
		if err != nil {
			return nil, err
		}
		return seal(wrap, dek, contentWrapAAD(next))
	}
}

// ContentKeyStatus is the operator view of a rotation: how many stored
// records each configured key still wraps, and how many name a key that is
// not configured (unreadable until that key is restored). Complete means
// every record is wrapped by the current key, so the previous key can be
// retired.
type ContentKeyStatus struct {
	Enabled         bool  `json:"enabled"`
	CurrentRecords  int64 `json:"current_records"`
	PreviousRecords int64 `json:"previous_records"`
	UnknownRecords  int64 `json:"unknown_records"`
	Complete        bool  `json:"complete"`
}

func contentKeyStatus(keys []config.ContentKey, usage []store.ContentKeyUsage) ContentKeyStatus {
	s := ContentKeyStatus{Enabled: true}
	for _, u := range usage {
		switch {
		case len(keys) > 0 && u.Ref == keys[0].Ref:
			s.CurrentRecords += u.Records
		case len(keys) > 1 && u.Ref == keys[1].Ref:
			s.PreviousRecords += u.Records
		default:
			s.UnknownRecords += u.Records
		}
	}
	s.Complete = s.PreviousRecords == 0 && s.UnknownRecords == 0
	return s
}

// CheckContentKeyRetirement refuses startup, with content_key_rotation on,
// while any unexpired stored capture is wrapped by a content key that is not
// configured: removing the previous key before the rewrap finished, or
// configuring a wrong key, would otherwise make those captures unreadable
// with nothing but a 503 on reveal to show for it. Nothing is changed.
func CheckContentKeyRetirement(ctx context.Context, st *store.Store, c *config.Config) error {
	if !c.Features["content_key_rotation"] {
		return nil
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		return err
	}
	refs, err := st.LiveContentKeyRefs(ctx)
	if err != nil {
		// Not a verdict on the keys: say so, so a slow or unavailable
		// database is not mistaken for a refused retirement.
		return fmt.Errorf("content key usage could not be checked: %w", err)
	}
	configured := map[string]bool{}
	for _, k := range keys {
		configured[k.Ref] = true
	}
	unknown := 0
	for _, ref := range refs {
		if !configured[ref] {
			unknown++
		}
	}
	if unknown > 0 {
		return fmt.Errorf("content key retirement refused: unexpired content captures are wrapped by %d content key(s) that are not configured; keep the old key as storage.content_encryption_previous_key_env until `gateway content-rewrap --apply` completes, or restore the right key", unknown)
	}
	return nil
}
