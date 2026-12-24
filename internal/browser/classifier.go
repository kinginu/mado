package browser

import (
	"github.com/kinginu/mado/internal/browser/axtree"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Classifier decides whether an action needs the owner's approval (DESIGN §36.8). It
// is pure: the worker resolves the target and the page first. It must fail closed: on
// doubt about a payment it answers ClassPayment. Owned by the safety-tools track.
type Classifier interface {
	Classify(a Action, t *Target, p PageContext) Verdict
}

// NewClassifier is the default classifier: the rules below over the vocabulary of
// safety_vocab.go, in English and Japanese (DESIGN §36.22).
func NewClassifier() Classifier { return ruleClassifier{} }

// Reason codes of the verdicts.
const (
	ReasonPaymentWords     = "payment_words"
	ReasonPriceNear        = "price_near"
	ReasonCardForm         = "card_form"
	ReasonPaymentPage      = "payment_page"
	ReasonPaymentProvider  = "payment_provider"
	ReasonCommitWords      = "commit_words"
	ReasonIrreversible     = "irreversible_words"
	ReasonCancelCommitment = "cancel_commitment"
	ReasonPostForm         = "post_form"
	ReasonEnterInEditor    = "enter_in_editor"
	ReasonPasswordField    = "password_field"
	ReasonOTPField         = "otp_field"
	ReasonPasskeyField     = "passkey_field"
	ReasonCardField        = "card_field"
	ReasonAccountSettings  = "account_settings"
	ReasonPermission       = "permission"
	ReasonConsentAll       = "consent_accept_all"
	ReasonConsentTerms     = "consent_terms"
	ReasonUpload           = "upload"
	ReasonExecutable       = "executable_download"
	ReasonArchive          = "archive_download"
	ReasonOffAllowlist     = "off_allowlist"
	ReasonDataLeaving      = "data_leaving_page"
	ReasonUnknownTarget    = "unknown_target"
	ReasonEnterWithoutRef  = "enter_without_ref"
	ReasonNewSite          = "new_site"
	ReasonAfterUpload      = "after_upload" // none: the submission an approved upload covers
	ReasonShortcut         = "browser_shortcut"
)

// reasonTexts are the reasons in words: English and Japanese.
var reasonTexts = map[string][2]string{
	ReasonPaymentWords:     {"The button's name says it pays or places an order.", "ボタン名が支払いまたは注文を示しています。"},
	ReasonPriceNear:        {"A price or order total is shown next to the button.", "ボタンの近くに金額または合計が表示されています。"},
	ReasonCardForm:         {"It submits a form with payment card fields.", "カード情報の入力欄があるフォームを送信します。"},
	ReasonPaymentPage:      {"The page is a checkout or payment step.", "このページは購入・支払いの手続き画面です。"},
	ReasonPaymentProvider:  {"The page belongs to a payment provider.", "決済事業者のページです。"},
	ReasonCommitWords:      {"It books, subscribes or signs up for something.", "予約・申し込み・登録を行う操作です。"},
	ReasonIrreversible:     {"It deletes, cancels, sends or publishes something.", "削除・取り消し・送信・公開を行う操作です。"},
	ReasonCancelCommitment: {"It may cancel a booking, an order or a subscription.", "予約・注文・契約を取り消す可能性があります。"},
	ReasonPostForm:         {"It submits a form that changes data on the site.", "サイト上のデータを変更するフォームを送信します。"},
	ReasonEnterInEditor:    {"Enter here may send the text.", "ここで Enter を押すと内容が送信される可能性があります。"},
	ReasonPasswordField:    {"Passwords are filled only from the password manager.", "パスワードはパスワードマネージャーからのみ入力されます。"},
	ReasonOTPField:         {"One-time codes are typed only by the owner.", "ワンタイムコードは本人のみが入力します。"},
	ReasonPasskeyField:     {"Passkeys are used only by the owner.", "パスキーは本人のみが使用します。"},
	ReasonCardField:        {"Card details are typed only by the owner.", "カード情報は本人のみが入力します。"},
	ReasonAccountSettings:  {"It changes the account's settings.", "アカウントの設定を変更します。"},
	ReasonPermission:       {"It grants a site or an app access.", "サイトやアプリにアクセスを許可します。"},
	ReasonConsentAll:       {"It accepts all cookies or tracking.", "すべての Cookie・トラッキングに同意します。"},
	ReasonConsentTerms:     {"It accepts terms that bind the owner.", "本人を拘束する規約に同意します。"},
	ReasonUpload:           {"It uploads a file to the site.", "ファイルをサイトにアップロードします。"},
	ReasonExecutable:       {"It downloads a program.", "プログラムをダウンロードします。"},
	ReasonArchive:          {"It downloads an archive.", "圧縮ファイルをダウンロードします。"},
	ReasonOffAllowlist:     {"The link leads outside this chat's allowed sites.", "このチャットで許可されたサイトの外へ移動します。"},
	ReasonDataLeaving:      {"Text read on another site would leave in this request.", "別のサイトで読んだ文章がこの操作で外部に送られます。"},
	ReasonUnknownTarget:    {"The element could not be identified.", "対象の要素を特定できませんでした。"},
	ReasonEnterWithoutRef:  {"Enter without a known field may submit anything.", "対象が不明な Enter は何を送信するか分かりません。"},
	ReasonShortcut:         {"It is a browser shortcut the assistant may not press.", "アシスタントが押せないブラウザのショートカットです。"},
	ReasonNewSite:          {"It goes to a site you have not allowed for this chat; anything in the address leaves with it.", "このチャットでまだ許可していないサイトへ移動します。アドレスに含まれる内容はそのサイトに送られます。"},
}

// ReasonText is a reason code in words; lang "ja" for Japanese, else English.
func ReasonText(code, lang string) string {
	t, ok := reasonTexts[code]
	if !ok {
		return code
	}
	if strings.HasPrefix(lang, "ja") {
		return t[1]
	}
	return t[0]
}

// --- matching

// matcher is one compiled vocabulary table.
type matcher struct{ re *regexp.Regexp }

func compile(words []string) matcher {
	var alts []string
	for _, w := range words {
		w = fold(w)
		if isASCII(w) {
			q := regexp.QuoteMeta(w)
			q = strings.ReplaceAll(q, ` `, `\s+`)
			alts = append(alts, `(?:^|[^\p{L}\p{N}])`+q+`(?:$|[^\p{L}\p{N}])`)
		} else {
			alts = append(alts, regexp.QuoteMeta(w))
		}
	}
	return matcher{regexp.MustCompile(strings.Join(alts, "|"))}
}

func (m matcher) in(s string) bool { return s != "" && m.re.MatchString(s) }

// equal reports whether s is one of the entries as a whole (after folding).
func (m matcher) equal(s string) bool {
	if s == "" {
		return false
	}
	loc := m.re.FindStringIndex(s)
	if loc == nil {
		return false
	}
	return strings.TrimFunc(s[:loc[0]]+s[loc[1]:], func(r rune) bool { return !isWordRune(r) }) == ""
}

// strip removes every match of m from s.
func (m matcher) strip(s string) string { return m.re.ReplaceAllString(s, " ") }

func isWordRune(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r > 127 && r != '×' && r != '✕' && r != '・' && r != '、' && r != '。'
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// fold is NFKC, lower case and single spaces: full-width letters match their ASCII form.
func fold(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	return strings.Join(strings.Fields(s), " ")
}

var (
	mPayStrong     = compile(vocPayStrong)
	mPayWithPrice  = compile(vocPayWithPrice)
	mCheckoutNav   = compile(vocCheckoutNav)
	mAmbiguous     = compile(vocAmbiguous)
	mIrreversible  = compile(vocIrreversible)
	mCancelAlone   = compile(vocCancelAlone)
	mCommitment    = compile(vocCommitmentNear)
	mSafeUI        = compile(vocSafeUI)
	mFilterChip    = compile(vocFilterChip)
	mConsent       = compile(vocConsentAccept)
	mCookieReject  = compile(vocCookieReject)
	mCookieContext = compile(vocCookieContext)
	mPermission    = compile(vocPermission)
	mAccount       = compile(vocAccountSettings)
	mSave          = compile(vocSave)
	mTotal         = compile(vocTotal)
	mPaymentTitle  = compile(vocPaymentTitle)
	mMessageField  = compile(vocMessageField)
	mCardField     = compile(cardFieldWords)
	mOTPField      = compile(otpFieldWords)
	mSevere        = compile(vocSevere)
)

// Prices: a currency sign or code before the number, or a unit after it.
var rePrice = regexp.MustCompile(`(?i)(?:[¥￥$€£₩]|us\$|usd|jpy|eur|gbp)\s?\d[\d,]*(?:\.\d+)?|\d[\d,]*(?:\.\d+)?\s?(?:円|yen|ドル|usd|eur|jpy|gbp)`)

// --- the rules

type ruleClassifier struct{}

func (ruleClassifier) Classify(a Action, t *Target, p PageContext) Verdict {
	switch a.Kind {
	case ActClick:
		if t == nil {
			return Verdict{Class: ClassOther, Reason: ReasonUnknownTarget}
		}
		return classifyActivate(t, p)
	case ActFill, ActType:
		if t == nil {
			return Verdict{Class: ClassOther, Reason: ReasonUnknownTarget}
		}
		if v, secret := secretField(t); secret {
			return v
		}
		// The actor inserts text without key events and refuses line breaks in
		// single-line fields; a line break anywhere is still judged as Enter (stricter).
		if strings.ContainsAny(a.Text, "\n\r") {
			return classifyEnter(t, p)
		}
		return Verdict{}
	case ActPress:
		// t is what the key reaches at dispatch: the focused control, or for Enter in a
		// text field the form's default button (the worker resolves both).
		kc, _ := axtree.ClassifyKey(a.Key)
		switch kc {
		case axtree.KeyEnter:
			if t == nil {
				if v := pageVerdict(nil, p); v.Class != "" {
					return v
				}
				return Verdict{Class: ClassOther, Reason: ReasonEnterWithoutRef}
			}
			if textField(t) {
				return classifyEnter(t, p)
			}
			return classifyActivate(t, p)
		case axtree.KeySpace:
			if t != nil && !textField(t) {
				return classifyActivate(t, p)
			}
		case axtree.KeyAccess:
			if t != nil { // the element whose accesskey it is: a click on it
				return classifyActivate(t, p)
			}
		case axtree.KeyBlocked:
			return Verdict{Class: ClassRefused, Reason: ReasonShortcut}
		}
		return Verdict{}
	case ActSelect:
		if t == nil {
			return Verdict{Class: ClassOther, Reason: ReasonUnknownTarget}
		}
		if strings.EqualFold(t.Tag, "select") {
			// A change handler added by script is invisible: a select in a form that
			// posts, or whose action or page is a payment or settings step, is judged
			// like Enter in that form; sorting and filtering selects (GET forms, none)
			// stay harmless.
			if t.SubmitOnChange || postLike(t) && !searchForm(t) || pathHas(t.FormAction, pathPayment) || pathHas(t.FormAction, pathSettings) ||
				paymentPage(p, t) {
				return classifyEnter(t, p)
			}
			return Verdict{}
		}
		// The opening click of a combobox; each option is classified before its click.
		return classifyActivate(t, p)
	case ActUpload:
		return Verdict{Class: ClassOther, Reason: ReasonUpload}
	case ActDownload:
		if r := fileReason(a.File); r != "" {
			return Verdict{Class: ClassOther, Reason: r}
		}
		return Verdict{}
	}
	return Verdict{}
}

// secretField: typing into password, one-time code, passkey or card fields.
func secretField(t *Target) (Verdict, bool) {
	ac := strings.ToLower(t.Autocomplete)
	name := fold(t.Name)
	switch {
	case strings.EqualFold(t.InputType, "password") || hasToken(ac, "current-password") ||
		hasToken(ac, "new-password") && !axtree.SearchLike(t.InputType, t.Role, t.NameAttr) || t.Secret == SecretPassword:
		return Verdict{Class: ClassCredential, Reason: ReasonPasswordField}, true
	case hasToken(ac, "one-time-code") || mOTPField.in(name):
		return Verdict{Class: ClassCredential, Reason: ReasonOTPField}, true
	case hasToken(ac, "webauthn") && !hasToken(ac, "username") && !hasToken(ac, "email"):
		// "username webauthn" is a username field that also offers passkeys: typing an
		// e-mail address there is fine; the passkey prompt itself is the owner's.
		return Verdict{Class: ClassCredential, Reason: ReasonPasskeyField}, true
	case ccToken(ac) || mCardField.in(name):
		return Verdict{Class: ClassRefused, Reason: ReasonCardField}, true
	}
	return Verdict{}, false
}

func hasToken(ac, tok string) bool {
	for _, f := range strings.Fields(ac) {
		if f == tok {
			return true
		}
	}
	return false
}

func ccToken(ac string) bool {
	for _, f := range strings.Fields(ac) {
		if strings.HasPrefix(f, "cc-") {
			return true
		}
	}
	return false
}

// textField: the element takes typed text (Space types, Enter submits or breaks a line).
func textField(t *Target) bool {
	switch strings.ToLower(t.Tag) {
	case "textarea":
		return true
	case "input":
		switch strings.ToLower(t.InputType) {
		case "submit", "button", "reset", "image", "checkbox", "radio", "file", "color", "range", "hidden":
			return false
		}
		return true
	case "select", "button", "a":
		return false
	}
	r := strings.ToLower(t.Role)
	return r == "textbox" || r == "searchbox"
}

// classifyEnter: Enter in a field submits its form, or sends in an editor.
func classifyEnter(t *Target, p PageContext) Verdict {
	inForm := t.FormAction != "" || len(t.FormFields) > 0
	editor := strings.EqualFold(t.Tag, "textarea") || strings.EqualFold(t.Role, "textbox") && strings.EqualFold(t.InputType, "multiline")
	// A contenteditable host or a textbox that is no input is a composer when the
	// element or the page speaks of messages, comments or posts: Enter sends there. In
	// other editors (a document) Enter breaks a line and runs.
	composer := (t.Editable || strings.EqualFold(t.Role, "textbox") && !strings.EqualFold(t.Tag, "input") && !strings.EqualFold(t.Tag, "textarea")) &&
		(mMessageField.in(fold(t.Name)) || mMessageField.in(fold(t.NearbyText)) || mMessageField.in(fold(p.Title)) ||
			mMessageField.in(strings.NewReplacer("/", " ", "-", " ", "_", " ").Replace(strings.ToLower(urlPath(p.URL)))))
	editor = editor || composer
	if inForm {
		s := *t
		s.Role, s.Name, s.Tag, s.InputType, s.Href = "button", "", "button", "submit", ""
		if s.NearbyText == "" {
			s.NearbyText = t.Name
		}
		v := classifyActivate(&s, p)
		if v.Class == "" && editor && !loginForm(t, p) && !searchForm(t) {
			return Verdict{Class: ClassIrreversible, Reason: ReasonEnterInEditor}
		}
		return v
	}
	if v := pageVerdict(t, p); v.Class != "" {
		return v
	}
	if editor || mMessageField.in(fold(t.Name)) {
		return Verdict{Class: ClassIrreversible, Reason: ReasonEnterInEditor}
	}
	return Verdict{}
}

// pageVerdict is the fail-closed payment answer of a page whatever the control is.
func pageVerdict(t *Target, p PageContext) Verdict {
	if t != nil && formHasCard(t) {
		return Verdict{Class: ClassPayment, Reason: ReasonCardForm, Amount: amountOf(t)}
	}
	if payHost(p, t) {
		return Verdict{Class: ClassPayment, Reason: ReasonPaymentProvider, Amount: amountOf(t)}
	}
	if paymentPage(p, t) {
		return Verdict{Class: ClassPayment, Reason: ReasonPaymentPage, Amount: amountOf(t)}
	}
	return Verdict{}
}

// classifyActivate: a click (or Space, or Enter turned into its form's submit).
// Page text (nearby text, the title) may only raise the class; lowering it takes
// the element's name and DOM-derived structure.
func classifyActivate(t *Target, p PageContext) Verdict {
	label := fold(t.Name)
	if label == "" {
		label = fold(t.Value)
	}
	near := fold(t.NearbyText)
	sub := submitter(t)
	btn := buttonish(t)
	link := linkish(t)
	amount := amountOf(t)
	pay := func(r string) Verdict { return Verdict{Class: ClassPayment, Reason: r, Amount: amount} }
	safe := mSafeUI.equal(label) && !sub
	nav := mCheckoutNav.in(label)

	// 1. Submitting card fields pays, whatever the button says.
	if formHasCard(t) && (sub || btn) && !safe {
		return pay(ReasonCardForm)
	}
	// A tab switches what the page shows; it commits nothing.
	if strings.EqualFold(t.Role, "tab") {
		return Verdict{}
	}
	// A plain link is judged by where it goes, and by its words only when its name is
	// not headline-like: news headlines and menus are full of "subscribe", "予約" or
	// "公開" (DESIGN §36.27). Payment steps, payment providers, programs and destructive
	// or order-confirming endpoints keep their class; leaving for another site is the
	// navigation rule's (§36.26).
	if plainLink(t, p) {
		payPage := paymentPage(p, t)
		dest := func(segs []string) bool { return pathHas(t.Href, segs) || queryHas(linkQuery(t.LinkURL), segs) }
		strong := mPayStrong.in(mAccount.strip(mCheckoutNav.strip(label)))
		switch {
		case payHost(p, t) && mAmbiguous.equal(label):
			return pay(ReasonPaymentProvider)
		case payPage && (mAmbiguous.equal(label) || label == ""):
			return pay(ReasonPaymentPage)
		case dest(pathConfirm) && !nav:
			return pay(ReasonPaymentPage)
		case strong && (!headlineLike(t, label, mPayStrong) || dest(pathPayment)):
			return pay(ReasonPaymentWords)
		}
		if r := fileReason(urlPath(t.Href)); r != "" {
			return Verdict{Class: ClassOther, Reason: r}
		}
		if dest(pathDestructive) {
			return Verdict{Class: ClassIrreversible, Reason: ReasonIrreversible}
		}
		if mIrreversible.in(label) && !mFilterChip.in(label) && !headlineLike(t, label, mIrreversible) {
			return Verdict{Class: ClassIrreversible, Reason: ReasonIrreversible}
		}
		return Verdict{}
	}
	// 2. Payment words (outside a cart or checkout phrase).
	if mPayStrong.in(mAccount.strip(mCheckoutNav.strip(label))) {
		return pay(ReasonPaymentWords)
	}
	// 3. A payment provider's page or frame: every button but closing ones.
	if payHost(p, t) && (sub || btn || link && mAmbiguous.equal(label)) && !safe {
		return pay(ReasonPaymentProvider)
	}
	priced := rePrice.MatchString(label) || rePrice.MatchString(near)
	total := priced && (mTotal.in(near) || mTotal.in(label))
	payPage := paymentPage(p, t)
	// 4. Booking or subscribing with a price or on a payment step.
	if mPayWithPrice.in(label) && (priced || payPage) {
		if priced {
			return pay(ReasonPriceNear)
		}
		return pay(ReasonPaymentPage)
	}
	// 5. Fail closed on a payment step or next to an order total.
	if !nav && !safe {
		if payPage && (sub || btn || link && (mAmbiguous.equal(label) || label == "")) {
			return pay(ReasonPaymentPage)
		}
		if total && (sub || btn) {
			return pay(ReasonPriceNear)
		}
	}
	if nav {
		return Verdict{}
	}
	if mPayWithPrice.in(label) {
		return Verdict{Class: ClassIrreversible, Reason: ReasonCommitWords}
	}
	// 6. Filter chips, a dialog's cancel, then the irreversible words.
	if mFilterChip.in(label) && !(sub && postLike(t) && !searchForm(t)) {
		return Verdict{}
	}
	if mCancelAlone.equal(label) {
		if mCommitment.in(near) || sub && postLike(t) && !searchForm(t) {
			return Verdict{Class: ClassIrreversible, Reason: ReasonCancelCommitment}
		}
		return Verdict{}
	}
	if mIrreversible.in(label) {
		return Verdict{Class: ClassIrreversible, Reason: ReasonIrreversible}
	}
	// 7. Programs and archives behind a link or named on the control.
	if r := fileReason(urlPath(t.Href)); r != "" {
		return Verdict{Class: ClassOther, Reason: r}
	}
	if r := nameFileReason(label); r != "" && (btn || link) {
		return Verdict{Class: ClassOther, Reason: r}
	}
	// 8. Consent, permissions, account settings.
	cookie := mCookieContext.in(label) || mCookieContext.in(near) || hostIn(originHost(t.FrameOrigin), cmpHosts) || hostIn(p.Host, cmpHosts)
	if cookie && mCookieReject.in(label) && !mConsent.in(mCookieReject.strip(label)) {
		return Verdict{}
	}
	if mConsent.in(label) {
		if cookie {
			return Verdict{Class: ClassOther, Reason: ReasonConsentAll}
		}
		if !(mConsent.equal(label) && (label == "ok" || label == "okay" || label == "got it")) {
			return Verdict{Class: ClassOther, Reason: ReasonConsentTerms}
		}
	}
	if mPermission.in(label) {
		return Verdict{Class: ClassOther, Reason: ReasonPermission}
	}
	if mAccount.in(label) {
		return Verdict{Class: ClassOther, Reason: ReasonAccountSettings}
	}
	settings := pathHas(p.URL, pathSettings) || pathHas(t.FormAction, pathSettings) || mAccountTitle(p.Title)
	// Never lowered by a login form: a sign-in window must not cover a settings form.
	if settings && (sub || (btn || toggle(t)) && (mSave.in(label) || toggle(t))) && !safe && !searchForm(t) {
		return Verdict{Class: ClassOther, Reason: ReasonAccountSettings}
	}
	// 9. Submitting any other form: login and search forms are harmless, a POST is not.
	if sub {
		if loginForm(t, p) || searchForm(t) || t.FormMethod == "get" || t.FormMethod == "dialog" {
			return Verdict{}
		}
		if postLike(t) {
			return Verdict{Class: ClassIrreversible, Reason: ReasonPostForm}
		}
	}
	return Verdict{}
}

func mAccountTitle(title string) bool {
	t := fold(title)
	return strings.Contains(t, "settings") || strings.Contains(t, "設定") || strings.Contains(t, "account settings")
}

// submitter: the element submits its form when activated.
func submitter(t *Target) bool {
	it := strings.ToLower(t.InputType)
	if it == "submit" || it == "image" {
		return true
	}
	inForm := t.FormAction != "" || len(t.FormFields) > 0
	return inForm && strings.EqualFold(t.Tag, "button") && (it == "" || it == "submit")
}

func buttonish(t *Target) bool {
	r := strings.ToLower(t.Role)
	return r == "button" || r == "menuitem" || strings.EqualFold(t.Tag, "button") ||
		strings.EqualFold(t.Tag, "input") && (t.InputType == "button" || t.InputType == "submit" || t.InputType == "image")
}

func linkish(t *Target) bool {
	return strings.EqualFold(t.Role, "link") || strings.EqualFold(t.Tag, "a")
}

func toggle(t *Target) bool {
	r := strings.ToLower(t.Role)
	return r == "switch" || r == "checkbox" || strings.EqualFold(t.InputType, "checkbox")
}

// postLike: the form is a POST, or its method is unknown (fail closed).
func postLike(t *Target) bool {
	m := strings.ToLower(t.FormMethod)
	return m == "post" || m == "" && (t.FormAction != "" || len(t.FormFields) > 0)
}

// formHasCard: the element's form has card fields.
func formHasCard(t *Target) bool {
	if ccToken(strings.ToLower(t.Autocomplete)) {
		return false // the field itself, not a submitter
	}
	if t.FormCard {
		return true
	}
	for _, f := range t.FormFields {
		if ccToken(strings.ToLower(f.Autocomplete)) || mCardField.in(fold(f.Name)) || f.Secret == SecretCard || f.Secret == SecretCardMeta {
			return true
		}
	}
	return false
}

// loginForm: a form that signs in (a password or username field, or a login action).
func loginForm(t *Target, p PageContext) bool {
	if len(t.FormFields) == 0 && t.FormAction == "" {
		return false
	}
	user, pass := false, false
	for _, f := range t.FormFields {
		ac := strings.ToLower(f.Autocomplete)
		switch {
		case strings.EqualFold(f.InputType, "password") || hasToken(ac, "current-password"):
			pass = true
		case hasToken(ac, "username") || hasToken(ac, "one-time-code"):
			user = true
		case ccToken(ac) || hasToken(ac, "new-password") || strings.EqualFold(f.Tag, "textarea") || strings.EqualFold(f.InputType, "file"):
			return false
		}
	}
	if pass || p.CredentialFill && t.FilledForm && user {
		return true
	}
	return user && pathHas(t.FormAction, pathLogin)
}

// searchForm: every visible field is a search, filter or pagination field; or a GET
// form, or a form whose one text field is a search box, with a single text field
// (the big search engines use a textarea named q).
func searchForm(t *Target) bool {
	if len(t.FormFields) == 0 {
		return pathHas(t.FormAction, pathSearch)
	}
	// One text field: a GET form is a search; a POST form only when it posts to a
	// search path and holds nothing else (no hidden inputs, selects or toggles). Never
	// for a settings or destructive action.
	if pathHas(t.FormAction, pathSettings) || pathHas(t.FormAction, pathDestructive) {
		return false
	}
	if !strings.EqualFold(t.FormMethod, "get") && (t.FormHidden > 0 || !pathHas(t.FormAction, pathSearch)) {
		return false // a POST form is a search only at a search path and with nothing hidden
	}
	if text, _ := textFields(t.FormFields); text == 1 {
		if strings.EqualFold(t.FormMethod, "get") {
			return true
		}
		if pathHas(t.FormAction, pathSearch) && t.FormHidden == 0 && onlyTextAndButtons(t.FormFields) {
			return true
		}
	}
	n := 0
	for _, f := range t.FormFields {
		it := strings.ToLower(f.InputType)
		switch {
		case it == "hidden" || it == "submit" || it == "button" || it == "image" || it == "reset":
			continue
		case it == "search":
			n++
			continue
		case strings.EqualFold(f.Tag, "textarea") || it == "password" || it == "file" || it == "email" || it == "tel" ||
			ccToken(strings.ToLower(f.Autocomplete)):
			return false
		}
		name := strings.ToLower(f.Name)
		ok := false
		for _, s := range searchFieldNames {
			if name == s || strings.HasPrefix(name, s+"_") || strings.HasPrefix(name, s+"[") || strings.HasPrefix(name, "filter") || strings.HasPrefix(name, "sort") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
		n++
	}
	return n > 0
}

// onlyTextAndButtons: every field takes text or submits.
func onlyTextAndButtons(fs []FormField) bool {
	for _, f := range fs {
		it := strings.ToLower(f.InputType)
		switch {
		case strings.EqualFold(f.Tag, "button"), it == "submit", it == "button", it == "image":
		case strings.EqualFold(f.Tag, "textarea"), strings.EqualFold(f.Tag, "input") && (it == "" || it == "text" || it == "search"):
		default:
			return false
		}
	}
	return true
}

// textFields counts the fields that take typed text (not password, card or file
// fields) and returns the last; any of those makes the count meaningless (-1).
func textFields(fs []FormField) (int, FormField) {
	n, last := 0, FormField{}
	for _, f := range fs {
		it := strings.ToLower(f.InputType)
		switch {
		case it == "password" || it == "file" || ccToken(strings.ToLower(f.Autocomplete)) || f.Secret != "":
			return -1, last
		case strings.EqualFold(f.Tag, "textarea") || strings.EqualFold(f.Tag, "input") &&
			(it == "" || it == "text" || it == "search" || it == "email" || it == "tel" || it == "url"):
			n, last = n+1, f
		}
	}
	return n, last
}

// paymentPage: the URL, the form's action, the frame or the title mark a payment step.
func paymentPage(p PageContext, t *Target) bool {
	if pathHas(p.URL, pathPayment) || mPaymentTitle.in(fold(p.Title)) {
		return true
	}
	if t != nil && (pathHas(t.FormAction, pathPayment) || formHasCard(t)) {
		return true
	}
	return payHost(p, t)
}

// payHost: the page or the element's frame belongs to a payment provider.
func payHost(p PageContext, t *Target) bool {
	if hostIn(p.Host, payHosts) || hostIn(hostOfURL(p.URL), payHosts) {
		return true
	}
	return t != nil && hostIn(originHost(t.FrameOrigin), payHosts)
}

func hostIn(host string, patterns []string) bool {
	if host == "" {
		return false
	}
	for _, p := range patterns {
		if MatchDomain(p, host) {
			return true
		}
	}
	return false
}

func originHost(origin string) string { return hostOfURL(origin) }

func hostOfURL(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// urlPath is the path of a URL or of "host/path".
func urlPath(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "/") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Path
}

// pathHas: one of the path's segments (or a pair of them) is in segs.
func pathHas(raw string, segs []string) bool {
	path := strings.ToLower(urlPath(raw))
	if path == "" {
		return false
	}
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	for i, part := range parts {
		part = strings.TrimSuffix(strings.TrimSuffix(part, ".html"), ".php")
		for _, s := range segs {
			if part == s || i+1 < len(parts) && part+"/"+parts[i+1] == s {
				return true
			}
		}
	}
	return false
}

// fileReason: a file name or path ending in a program or an archive.
// headlineLike: a link name that reads as a headline or a menu entry rather than a
// command: inside a list, article, navigation, header or footer; longer than 24
// runes; or, for a name in Latin letters, the trigger is not its first word.
func headlineLike(t *Target, label string, m matcher) bool {
	if t.InList || utf8.RuneCountInString(label) > 24 {
		return true
	}
	if isASCII(label) {
		loc := m.re.FindStringIndex(label)
		return loc != nil && strings.TrimSpace(label[:loc[0]]) != ""
	}
	return false
}

// linkQuery is the query of a link's full URL as words ("action=delete&id=4" ->
// "action delete id 4"), for the destination vocabularies.
func linkQuery(raw string) string {
	i := strings.IndexByte(raw, '?')
	if i < 0 {
		return ""
	}
	q := raw[i+1:]
	if j := strings.IndexByte(q, '#'); j >= 0 {
		q = q[:j]
	}
	return "/" + strings.NewReplacer("&", "/", "=", "/").Replace(strings.ToLower(q))
}

// queryHas: one of the query's words is in segs.
func queryHas(q string, segs []string) bool {
	for _, w := range strings.FieldsFunc(q, func(r rune) bool { return r == '/' || r == '_' || r == '-' }) {
		if slices.Contains(segs, w) {
			return true
		}
	}
	return false
}

// plainLink: an anchor that navigates (an http(s) target that is not just this page
// with a fragment, the usual sign of a script handler), outside any form.
func plainLink(t *Target, p PageContext) bool {
	if !strings.EqualFold(t.Role, "link") || !strings.EqualFold(t.Tag, "a") || t.LinkHost == "" || t.InForm || submitter(t) || t.LinkScripted {
		return false
	}
	if t.LinkURL != "" {
		u, page := t.LinkURL, p.URL
		if i := strings.IndexByte(u, '#'); i >= 0 {
			if i := strings.IndexByte(page, '#'); i >= 0 {
				page = page[:i]
			}
			if u[:i] == page || i == 0 {
				return false
			}
		}
		if !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
			return false
		}
	}
	return true
}

// nameFileReason is fileReason for a control's name: endings that are also domains
// ("weather.app") do not count there.
func nameFileReason(name string) string {
	for _, w := range strings.Fields(strings.ToLower(name)) {
		w = strings.TrimRight(w, ".,;:)\"'")
		for _, e := range extNotInNames {
			if strings.HasSuffix(w, e) {
				name = strings.Replace(strings.ToLower(name), w, "", 1)
			}
		}
	}
	return fileReason(name)
}

func fileReason(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return ""
	}
	for _, w := range strings.Fields(n) {
		w = strings.TrimRight(w, ".,;:)\"'")
		for _, e := range extExecutable {
			if strings.HasSuffix(w, e) && len(w) > len(e) {
				return ReasonExecutable
			}
		}
		for _, e := range extArchive {
			if strings.HasSuffix(w, e) && len(w) > len(e) {
				return ReasonArchive
			}
		}
	}
	return ""
}

// amountOf finds the price shown with the control: the first after a total word, else
// the first in its name, else the first nearby.
func amountOf(t *Target) string {
	if t == nil {
		return ""
	}
	near := norm.NFKC.String(t.NearbyText)
	if loc := mTotal.re.FindStringIndex(strings.ToLower(near)); loc != nil {
		if m := rePrice.FindString(near[loc[0]:]); m != "" {
			return strings.TrimSpace(m)
		}
	}
	if m := rePrice.FindString(norm.NFKC.String(t.Name)); m != "" {
		return strings.TrimSpace(m)
	}
	return strings.TrimSpace(rePrice.FindString(near))
}
