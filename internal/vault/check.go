package vault

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/kinginu/mado/internal/proto"
)

// Check is `mado vault check` (DESIGN §32.4): log in, unlock, sync, check the
// collection, write the listing, lock and log out again, for every account or the one
// named; it prints no secret, and for each failure what the owner should fix.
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

// hint says what to fix for a failed step, from the kind of the bw error.
func hint(a *Account, c *CLI, err error) string {
	server := a.Server
	if server == "" {
		server = "the Bitwarden cloud"
	}
	switch KindOf(err) {
	case KindTLS:
		return "the server's certificate is not trusted, or the URL is not https: for a private or self-signed CA set ca_file " +
			"in the vault file to its PEM certificate (bw reads NODE_EXTRA_CA_CERTS only, not the system's SSL_CERT_FILE)"
	case KindNetwork:
		return "cannot reach " + server + ": check `server` in the vault file and the network; behind a proxy set " +
			"https_proxy for the worker (bw ignores no_proxy)"
	case KindTimeout:
		return "bw did not answer in time: check the network to " + server
	case KindBadAPIKey:
		return "the API key was refused: copy client_id and client_secret again from the agent account's web vault " +
			"(Settings, Security, Keys, View API key); rotating the key invalidates the old one"
	case KindWrongPassword:
		return "the master password was refused: set master_password to the agent account's current master password"
	case KindNoBinary:
		return "bw was not found: install the Bitwarden CLI or set bw_bin in worker.toml"
	case KindLoggedIn:
		return "the CLI data directory is in an unexpected state: remove " + c.AppDir + " and check again"
	case KindUnknown, KindBadOutput:
		return "bw answered something mado does not know; run it by hand with BITWARDENCLI_APPDATA_DIR=" + c.AppDir +
			" to see the message, and compare its version with the one DESIGN §32.11 was verified with"
	}
	return ""
}

func withHint(step string, a *Account, c *CLI, err error) error {
	if h := hint(a, c, err); h != "" {
		return fmt.Errorf("%s: %w\n    fix: %s", step, err, h)
	}
	return fmt.Errorf("%s: %w", step, err)
}

func (b *Broker) checkOne(ctx context.Context, w io.Writer, a *Account) error {
	server := a.Server
	if server == "" {
		server = "bitwarden.com (default)"
	}
	fmt.Fprintf(w, "account %s (mado user %s)\n  server: %s\n  collection: %s\n  usernames: %s\n", a.Name, a.User, server, a.CollectionID, a.Username)
	if a.CAFile != "" {
		fmt.Fprintf(w, "  ca_file: %s\n", a.CAFile)
	}
	unlock, err := b.lockAccount(ctx, a)
	if err != nil {
		return err
	}
	defer unlock()
	c := b.cli(a)
	key, code, err := b.open(ctx, a, c)
	if code != "" {
		if code == proto.VaultNotConfigured {
			return fmt.Errorf("vault file: %v", err)
		}
		return withHint("login and unlock", a, c, err)
	}
	fmt.Fprintln(w, "  login and unlock: ok")
	defer func() {
		b.close(ctx, a, c, key)
		fmt.Fprintln(w, "  locked and logged out again")
	}()
	if err := c.Sync(ctx, key); err != nil {
		return withHint("sync", a, c, err)
	}
	fmt.Fprintln(w, "  sync: ok")
	if err := b.checkScope(ctx, w, a, c, key); err != nil {
		return err
	}
	items, err := b.refresh(ctx, a, c, key)
	if err != nil {
		return withHint("listing", a, c, err)
	}
	totp, reprompt, nopw := 0, 0, 0
	for _, it := range items {
		switch {
		case it.Reprompt:
			reprompt++
		case it.NoPassword:
			nopw++
		case it.TOTP:
			totp++
		}
	}
	fmt.Fprintf(w, "  visible logins: %d (%d with TOTP); listing written\n", len(items), totp)
	if reprompt > 0 {
		fmt.Fprintf(w, "  note: %d login(s) ask for master password re-prompt and are refused; turn the re-prompt off on items the agent may use\n", reprompt)
	}
	if nopw > 0 {
		fmt.Fprintf(w, "  note: %d login(s) show no password and are refused: either none is saved, or the agent's access to the "+
			"collection is \"Can view, except passwords\" (it must be \"Can view\")\n", nopw)
	}
	if len(items) == 0 {
		fmt.Fprintln(w, "  note: the collection holds no login yet")
	}
	return nil
}

// checkScope verifies the agent account sees the configured collection (bw lists an
// unknown collection id as empty, not as an error) and organization.
func (b *Broker) checkScope(ctx context.Context, w io.Writer, a *Account, c *CLI, key Secret) error {
	colls, err := c.Collections(ctx, key)
	if err != nil {
		return withHint("list collections", a, c, err)
	}
	var mine *Named
	var seen []string
	for i := range colls {
		seen = append(seen, colls[i].ID+" ("+colls[i].Name+")")
		if strings.EqualFold(colls[i].ID, a.CollectionID) {
			mine = &colls[i]
		}
	}
	if mine == nil {
		msg := "the agent account does not see collection " + a.CollectionID
		if len(seen) == 0 {
			msg += "; it sees no collection at all"
		} else {
			msg += "; it sees: " + strings.Join(seen, ", ")
		}
		return errors.New(msg + "\n    fix: in the organization, give the agent account \"Can view\" access to the collection, make " +
			"sure its membership is confirmed, and copy the collection's id into collection_id")
	}
	fmt.Fprintf(w, "  collection %q in organization %s: visible\n", mine.Name, mine.OrganizationID)
	if a.OrganizationID != "" && !strings.EqualFold(a.OrganizationID, mine.OrganizationID) {
		return fmt.Errorf("the collection belongs to organization %s, not organization_id %s\n    fix: correct organization_id (or remove it)",
			mine.OrganizationID, a.OrganizationID)
	}
	return nil
}
