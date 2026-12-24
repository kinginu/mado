package vwtest

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// Scenario is the server-side set-up of DESIGN §32.2: an owner, the agent account, an
// organization with a collection the agent can view, one it can view except
// passwords, one it is not in, and items covering what the broker must handle.
type Scenario struct {
	Owner, Agent           *Account
	ClientID, ClientSecret string // the agent's personal API key
	Org                    *Org
	AgentMember            string
	Shared                 string            // "can view"
	HidePw                 string            // "can view, except passwords"
	Private                string            // not shared with the agent
	Items                  map[string]string // label -> item id
	Plain                  map[string]Cipher // label -> what was stored
	Secrets                []string          // every secret value created here
	Bulk                   int
}

func secret(prefix string) string { return prefix + "-" + hex.EncodeToString(randBytes(8)) }

func ip(n int) *int { return &n }

// TOTPSeed is the base32 seed of the "totp" item (RFC 6238's example key).
const TOTPSeed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// Populate creates the scenario; bulk extra plain logins go into the shared collection.
func Populate(s *Server, bulk int) (*Scenario, error) {
	sc := &Scenario{Items: map[string]string{}, Plain: map[string]Cipher{}, Bulk: bulk}
	ownerPw, agentPw := secret("owner-master"), secret("agent-master")
	sc.Secrets = append(sc.Secrets, ownerPw, agentPw, TOTPSeed)
	var err error
	if sc.Owner, err = s.Register("owner@mado.test", ownerPw); err != nil {
		return nil, fmt.Errorf("register owner: %w", err)
	}
	if sc.Agent, err = s.Register("agent@mado.test", agentPw); err != nil {
		return nil, fmt.Errorf("register agent: %w", err)
	}
	if sc.ClientID, sc.ClientSecret, err = s.APIKey(sc.Agent); err != nil {
		return nil, fmt.Errorf("api key: %w", err)
	}
	sc.Secrets = append(sc.Secrets, sc.ClientSecret)
	if sc.Org, err = s.CreateOrg(sc.Owner, "mado test org"); err != nil {
		return nil, fmt.Errorf("organization: %w", err)
	}
	sc.Secrets = append(sc.Secrets, b64.EncodeToString(sc.Org.Key), b64.EncodeToString(sc.Agent.UserKey))
	if sc.AgentMember, err = s.AddMember(sc.Owner, sc.Org, sc.Agent); err != nil {
		return nil, fmt.Errorf("member: %w", err)
	}
	if sc.Shared, err = s.CreateCollection(sc.Owner, sc.Org, "mado-agent", Access{MemberID: sc.AgentMember, ReadOnly: true}); err != nil {
		return nil, fmt.Errorf("collection: %w", err)
	}
	if sc.HidePw, err = s.CreateCollection(sc.Owner, sc.Org, "mado-agent-hidden", Access{MemberID: sc.AgentMember, ReadOnly: true, HidePasswords: true}); err != nil {
		return nil, fmt.Errorf("collection: %w", err)
	}
	if sc.Private, err = s.CreateCollection(sc.Owner, sc.Org, "owner-only"); err != nil {
		return nil, fmt.Errorf("collection: %w", err)
	}
	login := func(name, user string, uris ...URI) Cipher {
		pw := secret("pw")
		sc.Secrets = append(sc.Secrets, pw)
		return Cipher{Type: 1, Name: name, Username: user, Password: pw, URIs: uris}
	}
	type spec struct {
		label string
		colls []string
		c     Cipher
	}
	totp := login("TOTP login", "totp@mado.test", URI{URI: "https://totp.example.com/"})
	totp.TOTP = TOTPSeed
	totpURI := login("TOTP otpauth login", "totp2@mado.test", URI{URI: "https://totp2.example.com/"})
	totpURI.TOTP = "otpauth://totp/Example:totp2?secret=" + TOTPSeed + "&issuer=Example&digits=8&period=60"
	reprompt := login("Reprompt login", "reprompt@mado.test", URI{URI: "https://reprompt.example.com/"})
	reprompt.Reprompt = 1
	nopass := login("No password login", "nopass@mado.test", URI{URI: "https://nopass.example.com/"})
	nopass.Password = ""
	jp := login("日本語のログイン 🔑", "山田太郎@例え.テスト", URI{URI: "https://jp.example.jp/"})
	big := login("Big notes login", "big@mado.test", URI{URI: "https://big.example.com/"})
	// The servers cap an encrypted field at 10000 characters: about 7 KB of text.
	big.Notes = secret("note") + strings.Repeat(" 長いメモ long notes", 270)
	big.Fields = [][2]string{{"pin", secret("field")}, {"recovery", secret("field")}}
	hist := login("History login", "hist@mado.test", URI{URI: "https://hist.example.com/"})
	hist.History = []string{secret("oldpw")}
	sc.Secrets = append(sc.Secrets, big.Fields[0][1], big.Fields[1][1], hist.History[0], big.Notes[:len("note-")+16])
	specs := []spec{
		{"plain", []string{sc.Shared}, login("Plain login", "plain@mado.test", URI{URI: "https://plain.example.com/login"})},
		{"multi", []string{sc.Shared}, login("Match types", "multi@mado.test",
			URI{URI: "https://multi.example.net/", Match: ip(0)},
			URI{URI: "https://host.example.org:8443/", Match: ip(1)},
			URI{URI: "https://sw.example.com/app/", Match: ip(2)},
			URI{URI: "https://exact.example.com/login?x=1", Match: ip(3)},
			URI{URI: "https://never.example.com/", Match: ip(5)},
			URI{URI: "androidapp://com.example.app"})},
		{"regex", []string{sc.Shared}, login("Regex only", "regex@mado.test", URI{URI: `^https://re\.example\.com/.*$`, Match: ip(4)})},
		{"totp", []string{sc.Shared}, totp},
		{"totp_uri", []string{sc.Shared}, totpURI},
		{"reprompt", []string{sc.Shared}, reprompt},
		{"nopass", []string{sc.Shared}, nopass},
		{"note", []string{sc.Shared}, Cipher{Type: 2, Name: "A secure note", Notes: secret("securenote")}},
		{"card", []string{sc.Shared}, Cipher{Type: 3, Name: "A card", CardNo: "4111111111111111"}},
		{"jp", []string{sc.Shared}, jp},
		{"big", []string{sc.Shared}, big},
		{"history", []string{sc.Shared}, hist},
		{"two_colls", []string{sc.Shared, sc.Private}, login("In two collections", "two@mado.test", URI{URI: "https://two.example.com/"})},
		{"hidden", []string{sc.HidePw}, login("Hidden password login", "hidden@mado.test", URI{URI: "https://hidden.example.com/"})},
		{"private", []string{sc.Private}, login("Owner only login", "private@mado.test", URI{URI: "https://private.example.com/"})},
	}
	sc.Secrets = append(sc.Secrets, specs[6].c.Notes)
	for _, sp := range specs {
		id, err := s.CreateOrgCipher(sc.Owner, sc.Org, sp.colls, sp.c)
		if err != nil {
			return nil, fmt.Errorf("item %s: %w", sp.label, err)
		}
		sc.Items[sp.label], sc.Plain[sp.label] = id, sp.c
	}
	personal := login("Owner personal login", "me@mado.test", URI{URI: "https://personal.example.com/"})
	if sc.Items["personal"], err = s.CreatePersonalCipher(sc.Owner, personal); err != nil {
		return nil, fmt.Errorf("personal item: %w", err)
	}
	sc.Plain["personal"] = personal
	for i := range bulk {
		c := Cipher{Type: 1, Name: fmt.Sprintf("Bulk %03d", i), Username: fmt.Sprintf("bulk%03d@mado.test", i),
			Password: secret("bulkpw"), URIs: []URI{{URI: fmt.Sprintf("https://bulk%03d.example.com/", i)}}}
		if _, err := s.CreateOrgCipher(sc.Owner, sc.Org, []string{sc.Shared}, c); err != nil {
			return nil, fmt.Errorf("bulk item %d: %w", i, err)
		}
	}
	return sc, nil
}
