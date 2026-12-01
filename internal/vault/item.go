package vault

// The JSON of `bw get item` and `bw list items` (DESIGN §32.11). Fields mado does not
// use are never decoded and are zeroed with the output buffer.

// ItemTypeLogin is Bitwarden's cipher type of a login item.
const ItemTypeLogin = 1

// Bitwarden's URI match types; a null match means the account's default (domain).
const (
	MatchDomain     = 0
	MatchHost       = 1
	MatchStartsWith = 2
	MatchExact      = 3
	MatchRegex      = 4
	MatchNever      = 5
)

// Item is one cipher.
type Item struct {
	ID             string   `json:"id"`
	OrganizationID string   `json:"organizationId"`
	CollectionIDs  []string `json:"collectionIds"`
	Type           int      `json:"type"`
	Reprompt       int      `json:"reprompt"`
	Name           string   `json:"name"`
	Login          *Login   `json:"login"`
	RevisionDate   string   `json:"revisionDate"`
}

// Login is the login part of an item.
type Login struct {
	URIs     []URI  `json:"uris"`
	Username Secret `json:"username"`
	Password Secret `json:"password"`
	TOTP     Secret `json:"totp"`
}

// URI is one of a login's URIs with its match type (nil = default).
type URI struct {
	URI   string `json:"uri"`
	Match *int   `json:"match"`
}

// Zero overwrites the item's secrets.
func (it *Item) Zero() {
	if it == nil || it.Login == nil {
		return
	}
	it.Login.Username.Zero()
	it.Login.Password.Zero()
	it.Login.TOTP.Zero()
}

func zeroItems(items []Item) {
	for i := range items {
		items[i].Zero()
	}
}

// Status is `bw status`.
type Status struct {
	ServerURL string `json:"serverUrl"`
	LastSync  string `json:"lastSync"`
	UserEmail string `json:"userEmail"`
	Status    string `json:"status"` // unauthenticated, locked, unlocked
}

// Status values.
const (
	StatusUnauthenticated = "unauthenticated"
	StatusLocked          = "locked"
	StatusUnlocked        = "unlocked"
)
