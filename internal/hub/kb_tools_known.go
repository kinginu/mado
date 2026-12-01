package hub

import (
	"context"
	"strconv"

	"github.com/kinginu/mado/internal/kb"
)

// A model's save resolves link, data-item and record targets as that reader sees them:
// a hidden subject reads like an absent one, so the checker's "unknown" problems confirm
// nothing. Targets the stored page already names stay known (the model reads them there).

type kbKnownFilterKey struct{}

type kbKnownFilter func(ctx context.Context, k *kb.KnownTargets) error

func withKnownFilter(ctx context.Context, f kbKnownFilter) context.Context {
	return context.WithValue(ctx, kbKnownFilterKey{}, f)
}

func knownFilterFrom(ctx context.Context) kbKnownFilter {
	f, _ := ctx.Value(kbKnownFilterKey{}).(kbKnownFilter)
	return f
}

// hideUnseen returns the filter for this session's saves; stored is the page's current
// HTML ("" for a new page).
func (t *kbToolSet) hideUnseen(stored string) kbKnownFilter {
	return func(ctx context.Context, k *kb.KnownTargets) error {
		v, err := t.view(ctx)
		if err != nil {
			return err
		}
		had := kb.CollectTargets(stored)
		keep := func(list []string) map[string]bool {
			m := map[string]bool{}
			for _, x := range list {
				m[x] = true
			}
			return m
		}
		hadItems, hadPages, hadRecords := keep(had.Items), keep(had.Pages), keep(had.Records)
		for id, ok := range k.Items {
			if !ok || hadItems[id] {
				continue
			}
			if seen, err := v.Item(ctx, id); err != nil {
				return err
			} else if !seen {
				k.Items[id] = false
			}
		}
		for id := range k.Pages {
			if hadPages[id] || id == k.Page {
				continue
			}
			if d, err := v.Page(ctx, id); err != nil {
				return err
			} else if d.Verdict == kb.Deny {
				delete(k.Pages, id)
			}
		}
		for ref, ok := range k.Records {
			if !ok || hadRecords[ref] {
				continue
			}
			typ := ""
			if id, err := strconv.ParseInt(ref, 10, 64); err == nil && t.h.records != nil {
				if r, err := t.h.records.Get(t.user(), id); err == nil {
					typ = r.Type
				}
			} else if m := recordTypeRefRe.FindStringSubmatch(ref); m != nil {
				typ = m[1]
			}
			if d, err := v.RecordType(ctx, typ); err != nil || d.Verdict == kb.Deny {
				k.Records[ref] = false
			}
		}
		return nil
	}
}
