package vault

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Check is `mado vault check` (DESIGN §32.4): log in, unlock, sync, count, write the
// listing and lock again, for every account or the one named; it prints no secret.
func (b *Broker) Check(ctx context.Context, w io.Writer, name string) error {
	if v, err := b.cli(&b.accounts[0]).Version(ctx); err == nil {
		fmt.Fprintf(w, "bw %s at %s\n", v, b.o.Bin)
	} else {
		fmt.Fprintf(w, "bw at %s does not answer --version (%v)\n", b.o.Bin, err)
	}
	failed, found := 0, false
	for i := range b.accounts {
		a := &b.accounts[i]
		if name != "" && a.Name != name {
			continue
		}
		found = true
		if err := b.checkOne(ctx, w, a); err != nil {
			fmt.Fprintf(w, "  FAILED: %v\n", err)
			failed++
		}
	}
	switch {
	case !found:
		return fmt.Errorf("no account named %q", name)
	case failed > 0:
		return fmt.Errorf("%d account(s) failed the check", failed)
	}
	return nil
}

func (b *Broker) checkOne(ctx context.Context, w io.Writer, a *Account) error {
	server := a.Server
	if server == "" {
		server = "bitwarden.com (default)"
	}
	fmt.Fprintf(w, "account %s (mado user %s)\n  server: %s\n  collection: %s\n  usernames: %s\n", a.Name, a.User, server, a.CollectionID, a.Username)
	unlock, err := b.lockAccount(ctx, a)
	if err != nil {
		return err
	}
	defer unlock()
	c := b.cli(a)
	st, err := c.Status(ctx)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	fmt.Fprintf(w, "  status: %s", st.Status)
	if st.UserEmail != "" {
		fmt.Fprintf(w, " (%s)", st.UserEmail)
	}
	fmt.Fprintln(w)
	if st.Status != StatusUnauthenticated && a.Server != "" && strings.TrimRight(st.ServerURL, "/") != strings.TrimRight(a.Server, "/") {
		return fmt.Errorf("the CLI is logged in to %s, not %s; remove %s and check again", st.ServerURL, a.Server, c.AppDir)
	}
	key, code := b.session(ctx, a, c)
	if code != "" {
		return errors.New(code)
	}
	fmt.Fprintln(w, "  login and unlock: ok")
	defer func() {
		if err := c.Lock(context.WithoutCancel(ctx), key); err != nil {
			fmt.Fprintf(w, "  lock: %v\n", err)
		} else {
			fmt.Fprintln(w, "  locked again")
		}
		key.Zero()
	}()
	if err := c.Sync(ctx, key); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	fmt.Fprintln(w, "  sync: ok")
	n, err := b.refresh(ctx, a, c, key)
	if err != nil {
		return fmt.Errorf("listing: %w", err)
	}
	d, _ := readCache(b.accountDir(a))
	totp := 0
	if d != nil {
		for _, it := range d.Items {
			if it.TOTP {
				totp++
			}
		}
	}
	fmt.Fprintf(w, "  visible logins: %d (%d with TOTP); listing written\n", n, totp)
	return nil
}
