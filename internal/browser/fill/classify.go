package fill

import (
	"regexp"
	"slices"
	"strings"

	"github.com/kinginu/mado/internal/proto"
)

// The discovery rules (DESIGN §36.24): scan.js reports a frame's inputs and buttons,
// Classify (pure) picks the login form and the step.

// Field is one input as scan.js reports it. Hint is the lower-cased name, id,
// placeholder, aria-label, title and label text; Near is the text just before it.
type Field struct {
	Idx       int    `json:"i"`
	Type      string `json:"type"`
	AC        string `json:"ac"`
	Hint      string `json:"hint"`
	Near      string `json:"near"`
	MaxLen    int    `json:"max"`
	InputMode string `json:"im"`
	Form      int    `json:"form"`  // index of its form in the frame, -1 without one
	Group     int    `json:"grp"`   // nearest ancestor holding several inputs (segmented boxes)
	Order     int    `json:"order"` // document order (open shadow roots inline)
	Why       string `json:"why"`   // "" when visible and usable, else the honeypot or state reason
	Shadow    bool   `json:"shadow"`
}

// Button is a button, submit input, link or role=button with its text.
type Button struct {
	Idx   int    `json:"i"`
	Text  string `json:"text"`
	Form  int    `json:"form"`
	Order int    `json:"order"`
	Vis   bool   `json:"vis"`
	// Submit: a submit control of its form (the only buttons whose words count for it).
	Submit bool `json:"submit"`
}

// Scan is one frame's report.
type Scan struct {
	Title   string   `json:"title"`
	URL     string   `json:"url"`
	Fields  []Field  `json:"fields"`
	Buttons []Button `json:"buttons"`
}

// Steps of a plan (FillReport.Step).
const (
	StepUsername = "username" // a username alone: the password comes on a later page
	StepPassword = "password" // a password alone (the username was given before)
	StepLogin    = "login"    // username and password together
	StepOTP      = "otp"      // a one-time code alone
	StepNone     = "none"
)

// Plan is what to fill in one frame. Code is set when the frame must not be filled
// (signup_form) or holds nothing (no_fields, passkey_only).
type Plan struct {
	Step     string
	Username *Field
	Password *Field
	OTP      []Field // one field, or the boxes of a segmented code in order
	Code     string
	Ignored  int // inputs left out as invisible or unusable (honeypots among them)
}

// Kinds lists the kinds of fields the plan fills.
func (p Plan) Kinds() []string {
	var k []string
	if p.Username != nil {
		k = append(k, "username")
	}
	if p.Password != nil {
		k = append(k, "password")
	}
	if len(p.OTP) > 0 {
		k = append(k, "otp")
	}
	return k
}

// Fillable reports a plan with something to fill.
func (p Plan) Fillable() bool { return p.Code == "" && p.Step != StepNone && p.Step != "" }

var (
	userRe     = regexp.MustCompile(`user|login|e-?mail|mail|account|member|log-?in|signin|ユーザ|ログイン|メール|アカウント|会員|利用者|お客様番号|ｉｄ|ＩＤ|(^|[^a-z])id([^a-z]|$)|userid|loginid`)
	notUserRe  = regexp.MustCompile(`search|query|captcha|coupon|promo|zip|postal|郵便|検索|クーポン|newsletter|subscribe`)
	newPwRe    = regexp.MustCompile(`confirm|repeat|retype|again|verify|new.?pass|passwor[dt].?2|確認|再入力|新しい|もう一度`)
	otpRe      = regexp.MustCompile(`otp|one.?time|totp|2fa|mfa|two.?factor|verif|auth.?code|passcode|security.?code|(^|[^a-z])code([^a-z]|$)|(^|[^a-z])pin([^a-z]|$)|token|認証|確認コード|ワンタイム|セキュリティコード|コード`)
	notOTPRe   = regexp.MustCompile(`promo|coupon|zip|postal|cvc|cvv|card|郵便|クーポン|カード|captcha`)
	signupRe   = regexp.MustCompile(`sign.?up|register|create.*account|join|新規登録|会員登録|アカウント(を)?作成|登録する|新規会員`)
	passkeyRe  = regexp.MustCompile(`passkey|pass key|security key|face id|touch id|windows hello|パスキー|生体認証|セキュリティキー`)
	userACRe   = regexp.MustCompile(`(^|\s)(username|email)(\s|$)`)
	badUserAC  = regexp.MustCompile(`one-time-code|new-password|current-password|cc-|address|postal|street|given-name|family-name|(^|\s)name($|\s)|tel-|organization`)
	textyTypes = []string{"", "text", "email", "tel"}
	otpTypes   = []string{"", "text", "tel", "number", "password"}
)

func hasAC(f Field, tok string) bool {
	for _, t := range strings.Fields(f.AC) {
		if t == tok {
			return true
		}
	}
	return false
}

func usable(f Field) bool { return f.Why == "" }

func isNewPassword(f Field) bool {
	return hasAC(f, "new-password") || (!hasAC(f, "current-password") && newPwRe.MatchString(f.Hint))
}

func isOTP(f Field) bool {
	if hasAC(f, "one-time-code") {
		return true
	}
	if !slices.Contains(otpTypes, f.Type) || strings.HasPrefix(f.AC, "cc-") || notOTPRe.MatchString(f.Hint+" "+f.Near) {
		return false
	}
	numeric := f.InputMode == "numeric" || f.Type == "tel" || f.Type == "number" || (f.MaxLen >= 4 && f.MaxLen <= 10)
	return numeric && otpRe.MatchString(f.Hint+" "+f.Near)
}

func userScore(f Field) int {
	if !slices.Contains(textyTypes, f.Type) || badUserAC.MatchString(f.AC) || notUserRe.MatchString(f.Hint) {
		return -1
	}
	s := 0
	switch {
	case hasAC(f, "username"):
		s += 10
	case hasAC(f, "email"):
		s += 8
	}
	if userACRe.MatchString(f.AC) && hasAC(f, "webauthn") {
		s++
	}
	if f.Type == "email" {
		s += 5
	}
	if userRe.MatchString(f.Hint) || userRe.MatchString(f.Near) {
		s += 4
	}
	return s
}

// segments finds a segmented code: 4 to 8 boxes of one character in one group, in a row.
func segments(fs []Field) []Field {
	byGroup := map[int][]Field{}
	for _, f := range fs {
		if f.MaxLen == 1 && f.Group >= 0 && slices.Contains(otpTypes, f.Type) && !strings.HasPrefix(f.AC, "cc-") {
			byGroup[f.Group] = append(byGroup[f.Group], f)
		}
	}
	var best []Field
	for _, g := range byGroup {
		if len(g) >= 4 && len(g) <= 8 && len(g) > len(best) {
			best = g
		}
	}
	slices.SortFunc(best, func(a, b Field) int { return a.Order - b.Order })
	return best
}

type group struct {
	form    int
	fields  []Field
	buttons []Button
}

// Classify decides the plan for one frame's scan.
func Classify(s Scan) Plan {
	var groups []*group
	byForm := map[int]*group{}
	ignored := 0
	for _, f := range s.Fields {
		if !usable(f) {
			ignored++
			continue
		}
		g := byForm[f.Form]
		if g == nil {
			g = &group{form: f.Form}
			byForm[f.Form] = g
			groups = append(groups, g)
		}
		g.fields = append(g.fields, f)
	}
	for _, b := range s.Buttons {
		if g := byForm[b.Form]; g != nil && b.Vis {
			g.buttons = append(g.buttons, b)
		}
	}
	var best Plan
	rank := func(p Plan) int {
		switch {
		case p.Code == proto.VaultSignupForm:
			return 1
		case p.Step == StepLogin:
			return 6
		case p.Step == StepPassword:
			return 5
		case p.Step == StepOTP:
			return 4
		case p.Step == StepUsername:
			return 3
		}
		return 0
	}
	for _, g := range groups {
		if p := classifyGroup(g); rank(p) > rank(best) {
			best = p
		}
	}
	best.Ignored = ignored
	if best.Step == "" {
		best.Step = StepNone
	}
	if best.Step == StepNone && best.Code == "" {
		best.Code = proto.VaultNoFields
		for _, b := range s.Buttons {
			if b.Vis && passkeyRe.MatchString(b.Text) {
				best.Code = proto.VaultPasskeyOnly
			}
		}
	}
	return best
}

func classifyGroup(g *group) Plan {
	var pws, cur, fresh []Field
	for _, f := range g.fields {
		if f.Type != "password" || isOTP(f) && !hasAC(f, "current-password") && f.MaxLen > 0 && f.MaxLen <= 10 {
			continue
		}
		pws = append(pws, f)
		if hasAC(f, "current-password") {
			cur = append(cur, f)
		}
		if isNewPassword(f) {
			fresh = append(fresh, f)
		}
	}
	signupWords := false
	for _, b := range g.buttons {
		if g.form >= 0 && b.Submit && signupRe.MatchString(b.Text) {
			signupWords = true
		}
	}
	// A form asking for a new password must not receive the stored one.
	if len(fresh) > 0 || (len(pws) >= 2 && len(cur) == 0) || (len(pws) > 0 && len(cur) == 0 && signupWords) {
		return Plan{Step: StepNone, Code: proto.VaultSignupForm}
	}
	p := Plan{}
	if len(pws) > 0 {
		pw := pws[0]
		if len(cur) > 0 {
			pw = cur[0]
		}
		p.Password = &pw
	}
	// The one-time code: the autocomplete token, a named numeric field, or boxes.
	if seg := segments(g.fields); len(seg) > 0 {
		p.OTP = seg
	} else {
		for _, f := range g.fields {
			if isOTP(f) && (p.Password == nil || f.Idx != p.Password.Idx) {
				p.OTP = []Field{f}
				break
			}
		}
	}
	otp := map[int]bool{}
	for _, f := range p.OTP {
		otp[f.Idx] = true
	}
	// The username: the best scored text field, before the password when there is one.
	var user *Field
	bestScore := -1
	for _, f := range g.fields {
		if f.Type == "password" || otp[f.Idx] {
			continue
		}
		s := userScore(f)
		if s < 0 {
			continue
		}
		if p.Password != nil {
			if f.Order > p.Password.Order {
				s -= 3
			} else {
				s += 3
			}
		}
		if s > bestScore || (s == bestScore && p.Password != nil && f.Order < p.Password.Order && user != nil && f.Order > user.Order) {
			ff := f
			user, bestScore = &ff, s
		}
	}
	switch {
	case p.Password != nil:
		if user != nil && bestScore >= 0 {
			p.Username, p.Step = user, StepLogin
		} else {
			p.Step = StepPassword
		}
	case len(p.OTP) > 0:
		p.Step = StepOTP
	case user != nil && bestScore >= 4:
		p.Username, p.Step = user, StepUsername
	default:
		p.Step = StepNone
	}
	return p
}
