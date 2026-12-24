package vwtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Account is a user created here, with what a client would hold after logging in.
type Account struct {
	Email, Password string
	UserID          string
	UserKey         []byte // 64 bytes
	PubDER          []byte
	pwHash          string
	token           string
}

// Org is an organization and its symmetric key.
type Org struct {
	ID  string
	Key []byte
}

// URI is one login URI; Match nil is the default.
type URI struct {
	URI   string
	Match *int
}

// Cipher is a plain item, encrypted on creation.
type Cipher struct {
	Type     int // 1 login, 2 secure note, 3 card
	Name     string
	Notes    string
	Username string
	Password string
	TOTP     string
	URIs     []URI
	Fields   [][2]string // name, value (text fields)
	Reprompt int
	CardNo   string
	History  []string // former passwords
}

func (s *Server) do(method, path, token string, body any, form url.Values, out any) error {
	var rd io.Reader
	ctype := ""
	switch {
	case form != nil:
		rd, ctype = strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	case body != nil:
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd, ctype = bytes.NewReader(b), "application/json"
	}
	req, err := http.NewRequest(method, s.URL+path, rd)
	if err != nil {
		return err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Bitwarden-Client-Name", "web")
	req.Header.Set("Bitwarden-Client-Version", "2026.11.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	rb, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %.300s", method, path, res.Status, rb)
	}
	if out != nil && len(rb) > 0 {
		if err := json.Unmarshal(rb, out); err != nil {
			// The verification token comes back as a bare JSON string.
			return fmt.Errorf("%s %s: %v", method, path, err)
		}
	}
	return nil
}

// Register creates an account the way the web vault's sign-up does.
func (s *Server) Register(email, password string) (*Account, error) {
	var tok string
	if err := s.do("POST", "/identity/accounts/register/send-verification-email", "",
		map[string]any{"email": email, "name": strings.Split(email, "@")[0]}, nil, &tok); err != nil {
		return nil, err
	}
	mk := masterKey(password, email)
	a := &Account{Email: email, Password: password, UserKey: randBytes(64), pwHash: passwordHash(mk, password)}
	pub, encPriv, pubDER, err := keyPair(a.UserKey)
	if err != nil {
		return nil, err
	}
	a.PubDER = pubDER
	if err := s.do("POST", "/identity/accounts/register/finish", "", map[string]any{
		"email": email, "emailVerificationToken": tok, "masterPasswordHash": a.pwHash,
		"userSymmetricKey": encrypt(stretch(mk), a.UserKey), "kdf": 0, "kdfIterations": KDFIterations,
		"userAsymmetricKeys": map[string]any{"publicKey": pub, "encryptedPrivateKey": encPriv},
	}, nil, nil); err != nil {
		return nil, err
	}
	if err := s.Login(a); err != nil {
		return nil, err
	}
	return a, nil
}

// Login gets an access token with the password grant (the web vault's login).
func (s *Server) Login(a *Account) error {
	var tr struct {
		AccessToken string `json:"access_token"`
	}
	f := url.Values{"grant_type": {"password"}, "username": {a.Email}, "password": {a.pwHash}, "scope": {"api offline_access"},
		"client_id": {"web"}, "deviceType": {"9"}, "deviceIdentifier": {"6f1c6c4e-8b1c-4c56-9b0a-" + fmt.Sprintf("%012x", len(a.Email))},
		"deviceName": {"mado-vwtest"}}
	if err := s.do("POST", "/identity/connect/token", "", nil, f, &tr); err != nil {
		return err
	}
	a.token = tr.AccessToken
	var p struct {
		ID string `json:"id"`
	}
	if err := s.do("GET", "/api/accounts/profile", a.token, nil, nil, &p); err != nil {
		return err
	}
	a.UserID = p.ID
	return nil
}

// APIKey is the account's personal API key, read like the web vault's "View API key".
func (s *Server) APIKey(a *Account) (clientID, secret string, err error) {
	var r struct {
		APIKey string `json:"apiKey"`
	}
	if err := s.do("POST", "/api/accounts/api-key", a.token, map[string]any{"masterPasswordHash": a.pwHash}, nil, &r); err != nil {
		return "", "", err
	}
	return "user." + a.UserID, r.APIKey, nil
}

// RotateAPIKey replaces the account's API key (the old one stops working).
func (s *Server) RotateAPIKey(a *Account) (string, error) {
	var r struct {
		APIKey string `json:"apiKey"`
	}
	err := s.do("POST", "/api/accounts/rotate-api-key", a.token, map[string]any{"masterPasswordHash": a.pwHash}, nil, &r)
	return r.APIKey, err
}

// CreateOrg creates an organization owned by owner (its default collection is unused).
func (s *Server) CreateOrg(owner *Account, name string) (*Org, error) {
	o := &Org{Key: randBytes(64)}
	wrapped, err := rsaWrap(owner.PubDER, o.Key)
	if err != nil {
		return nil, err
	}
	pub, encPriv, _, err := keyPair(o.Key)
	if err != nil {
		return nil, err
	}
	var r struct {
		ID string `json:"id"`
	}
	if err := s.do("POST", "/api/organizations", owner.token, map[string]any{
		"name": name, "billingEmail": owner.Email, "collectionName": encrypt(o.Key, []byte("Default collection")),
		"key": wrapped, "keys": map[string]any{"publicKey": pub, "encryptedPrivateKey": encPriv}, "planType": 0,
	}, nil, &r); err != nil {
		return nil, err
	}
	o.ID = r.ID
	return o, nil
}

// Access is a member's access to a collection.
type Access struct {
	MemberID      string
	ReadOnly      bool
	HidePasswords bool
}

// CreateCollection creates a collection with the given member access.
func (s *Server) CreateCollection(owner *Account, o *Org, name string, access ...Access) (string, error) {
	users := []map[string]any{}
	for _, a := range access {
		users = append(users, map[string]any{"id": a.MemberID, "readOnly": a.ReadOnly, "hidePasswords": a.HidePasswords, "manage": false})
	}
	var r struct {
		ID string `json:"id"`
	}
	err := s.do("POST", "/api/organizations/"+o.ID+"/collections", owner.token, map[string]any{
		"name": encrypt(o.Key, []byte(name)), "groups": []any{}, "users": users, "externalId": nil}, nil, &r)
	return r.ID, err
}

// SetCollectionAccess replaces a collection's member access.
func (s *Server) SetCollectionAccess(owner *Account, o *Org, collID, name string, access ...Access) error {
	users := []map[string]any{}
	for _, a := range access {
		users = append(users, map[string]any{"id": a.MemberID, "readOnly": a.ReadOnly, "hidePasswords": a.HidePasswords, "manage": false})
	}
	return s.do("PUT", "/api/organizations/"+o.ID+"/collections/"+collID, owner.token, map[string]any{
		"name": encrypt(o.Key, []byte(name)), "groups": []any{}, "users": users, "externalId": nil}, nil, nil)
}

// AddMember invites member as a plain user and confirms it (without mail the server
// accepts an invitation of an existing user at once); it returns the membership id.
func (s *Server) AddMember(owner *Account, o *Org, member *Account) (string, error) {
	if err := s.do("POST", "/api/organizations/"+o.ID+"/users/invite", owner.token, map[string]any{
		"emails": []string{member.Email}, "groups": []any{}, "type": 2, "collections": []any{}, "permissions": map[string]any{},
	}, nil, nil); err != nil {
		return "", err
	}
	var list struct {
		Data []struct {
			ID     string `json:"id"`
			UserID string `json:"userId"`
			Email  string `json:"email"`
			Status int    `json:"status"`
		} `json:"data"`
	}
	if err := s.do("GET", "/api/organizations/"+o.ID+"/users", owner.token, nil, nil, &list); err != nil {
		return "", err
	}
	for _, m := range list.Data {
		if strings.EqualFold(m.Email, member.Email) {
			wrapped, err := rsaWrap(member.PubDER, o.Key)
			if err != nil {
				return "", err
			}
			if m.Status != 1 {
				return "", fmt.Errorf("member %s has status %d, want 1 (accepted)", member.Email, m.Status)
			}
			return m.ID, s.do("POST", "/api/organizations/"+o.ID+"/users/"+m.ID+"/confirm", owner.token, map[string]any{"key": wrapped}, nil, nil)
		}
	}
	return "", fmt.Errorf("member %s not found after the invitation", member.Email)
}

func (c *Cipher) body(key []byte, owner *Account, orgID string) map[string]any {
	m := map[string]any{"type": c.Type, "name": encrypt(key, []byte(c.Name)), "notes": encStr(key, c.Notes),
		"favorite": false, "reprompt": c.Reprompt, "encryptedFor": owner.UserID, "folderId": nil}
	if orgID != "" {
		m["organizationId"] = orgID
	}
	var fields []map[string]any
	for _, f := range c.Fields {
		fields = append(fields, map[string]any{"type": 0, "name": encrypt(key, []byte(f[0])), "value": encStr(key, f[1])})
	}
	m["fields"] = fields
	switch c.Type {
	case 1:
		uris := []map[string]any{}
		for _, u := range c.URIs {
			uris = append(uris, map[string]any{"uri": encrypt(key, []byte(u.URI)), "match": u.Match})
		}
		m["login"] = map[string]any{"username": encStr(key, c.Username), "password": encStr(key, c.Password),
			"totp": encStr(key, c.TOTP), "uris": uris}
		var hist []map[string]any
		for _, p := range c.History {
			hist = append(hist, map[string]any{"password": encrypt(key, []byte(p)), "lastUsedDate": time.Now().UTC().Format(time.RFC3339)})
		}
		m["passwordHistory"] = hist
	case 2:
		m["secureNote"] = map[string]any{"type": 0}
	case 3:
		m["card"] = map[string]any{"cardholderName": encStr(key, "Test Holder"), "number": encStr(key, c.CardNo),
			"brand": encStr(key, "Visa"), "expMonth": encStr(key, "12"), "expYear": encStr(key, "2030"), "code": encStr(key, "123")}
	}
	return m
}

// CreateOrgCipher creates an item of the organization in the given collections.
func (s *Server) CreateOrgCipher(owner *Account, o *Org, collections []string, c Cipher) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	err := s.do("POST", "/api/ciphers/create", owner.token, map[string]any{"cipher": c.body(o.Key, owner, o.ID), "collectionIds": collections}, nil, &r)
	return r.ID, err
}

// CreatePersonalCipher creates an item in owner's own vault.
func (s *Server) CreatePersonalCipher(owner *Account, c Cipher) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	err := s.do("POST", "/api/ciphers", owner.token, c.body(owner.UserKey, owner, ""), nil, &r)
	return r.ID, err
}

// UpdateOrgCipher replaces an organization item's content.
func (s *Server) UpdateOrgCipher(owner *Account, o *Org, id string, c Cipher) error {
	return s.do("PUT", "/api/ciphers/"+id, owner.token, c.body(o.Key, owner, o.ID), nil, nil)
}

// SetCipherCollections moves an organization item to exactly these collections.
func (s *Server) SetCipherCollections(owner *Account, id string, collections []string) error {
	return s.do("PUT", "/api/ciphers/"+id+"/collections-admin", owner.token, map[string]any{"collectionIds": collections}, nil, nil)
}

// DeleteCipher deletes an item for good.
func (s *Server) DeleteCipher(owner *Account, id string) error {
	return s.do("DELETE", "/api/ciphers/"+id+"/admin", owner.token, nil, nil, nil)
}
