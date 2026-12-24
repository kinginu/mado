package vault

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"

	"github.com/kinginu/mado/internal/proto"
)

// The vault file (DESIGN §32.4): the agent accounts' API keys and master passwords,
// keyed by mado user. Only the worker's owner writes it; mode 0600 or the feature is off.

// Username policies: what of an item's username leaves the worker.
const (
	UsernameMasked = "masked" // the card shows a masked form; the model sees none (default)
	UsernameCard   = "card"   // the card shows it; the model sees none
	UsernameModel  = "model"  // the card and the listing for the model show it
)

// Account is one [[account]] without its secrets.
type Account struct {
	Name           string `toml:"name"` // local label: the data directory, `mado vault check --account`
	User           string `toml:"user"` // the mado user: the OIDC sub or the e-mail the hub knows
	Server         string `toml:"server"`
	OrganizationID string `toml:"organization_id"`
	CollectionID   string `toml:"collection_id"`
	Username       string `toml:"username"`
	CAFile         string `toml:"ca_file"` // PEM bundle bw trusts for Server (a private CA)
}

// secrets are an account's credentials for one release; zero them after.
type secrets struct {
	ClientID, ClientSecret, Password Secret
}

func (s *secrets) zero() {
	if s != nil {
		s.ClientID.Zero()
		s.ClientSecret.Zero()
		s.Password.Zero()
	}
}

type fileAccount struct {
	Account
	ClientID       string `toml:"client_id"`
	ClientSecret   string `toml:"client_secret"`
	MasterPassword string `toml:"master_password"`
}

type fileDoc struct {
	Account []fileAccount `toml:"account"`
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// checkPrivate refuses a file that is not a regular file of this user without group
// or other permissions.
func checkPrivate(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; it must be 0600 (chmod 600 %s)", path, fi.Mode().Perm(), path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by this user", path)
	}
	return nil
}

func readFile(path string) ([]fileAccount, error) {
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	var doc fileDoc
	md, err := toml.DecodeFile(path, &doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, redactTOMLError(err))
	}
	if und := md.Undecoded(); len(und) > 0 {
		return nil, fmt.Errorf("%s: unknown keys %v", path, und)
	}
	return doc.Account, nil
}

// redactTOMLError keeps a parse error's position and drops the quoted input, which
// could be part of a password.
func redactTOMLError(err error) error {
	var pe toml.ParseError
	if errors.As(err, &pe) {
		return fmt.Errorf("syntax error on line %d", pe.Position.Line)
	}
	return errors.New("cannot be parsed")
}

// LoadAccounts reads and validates the vault file and returns the accounts without
// their secrets.
func LoadAccounts(path string) ([]Account, error) {
	fas, err := readFile(path)
	if err != nil {
		return nil, err
	}
	if len(fas) == 0 {
		return nil, fmt.Errorf("%s: no [[account]]", path)
	}
	names, users := map[string]bool{}, map[string]bool{}
	var out []Account
	for i, fa := range fas {
		a := fa.Account
		where := fmt.Sprintf("%s: account %d", path, i+1)
		switch {
		case !nameRe.MatchString(a.Name):
			return nil, fmt.Errorf("%s: name must be 1-32 of a-z 0-9 _ - (it names a directory)", where)
		case names[a.Name]:
			return nil, fmt.Errorf("%s: name %q appears twice", where, a.Name)
		case a.User == "" || len(a.User) > 320 || strings.ContainsAny(a.User, " \t\r\n"):
			return nil, fmt.Errorf("%s (%s): user must be the mado user's sub or e-mail", where, a.Name)
		case users[strings.ToLower(a.User)]:
			return nil, fmt.Errorf("%s (%s): user %q has two accounts; one agent account per mado user", where, a.Name, a.User)
		case !proto.ValidVaultRef(a.CollectionID):
			return nil, fmt.Errorf("%s (%s): collection_id must be the collection's id (a UUID)", where, a.Name)
		case a.OrganizationID != "" && !proto.ValidVaultRef(a.OrganizationID):
			return nil, fmt.Errorf("%s (%s): organization_id must be a UUID", where, a.Name)
		case fa.ClientID == "" || fa.ClientSecret == "" || fa.MasterPassword == "":
			return nil, fmt.Errorf("%s (%s): client_id, client_secret and master_password are required", where, a.Name)
		}
		if err := validServer(a.Server); err != nil {
			return nil, fmt.Errorf("%s (%s): %v", where, a.Name, err)
		}
		if err := validCAFile(a.CAFile); err != nil {
			return nil, fmt.Errorf("%s (%s): %v", where, a.Name, err)
		}
		switch a.Username {
		case "":
			a.Username = UsernameMasked
		case UsernameMasked, UsernameCard, UsernameModel:
		default:
			return nil, fmt.Errorf("%s (%s): username must be masked, card or model", where, a.Name)
		}
		names[a.Name], users[strings.ToLower(a.User)] = true, true
		out = append(out, a)
	}
	return out, nil
}

// validServer accepts "" (bitwarden.com) and https URLs: bw 2026.11 refuses plain
// http even on loopback ("Insecure URL not allowed").
func validServer(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("server must be an https:// URL (the Bitwarden CLI refuses http, even on loopback)")
	}
	return nil
}

// validCAFile accepts "" or an absolute path to a readable PEM file.
func validCAFile(p string) error {
	if p == "" {
		return nil
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("ca_file %q must be an absolute path", p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("ca_file: %v", err)
	}
	if !strings.Contains(string(b), "-----BEGIN CERTIFICATE-----") {
		return fmt.Errorf("ca_file %s holds no PEM certificate", p)
	}
	return nil
}

// readSecrets reads one account's credentials from the file again, for one release.
func readSecrets(path, name string) (*secrets, error) {
	fas, err := readFile(path)
	if err != nil {
		return nil, err
	}
	for i := range fas {
		if fas[i].Name == name {
			return &secrets{ClientID: Secret(fas[i].ClientID), ClientSecret: Secret(fas[i].ClientSecret),
				Password: Secret(fas[i].MasterPassword)}, nil
		}
	}
	return nil, fmt.Errorf("account %s is no longer in %s", name, path)
}
