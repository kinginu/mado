package browser

// The classifier's vocabulary (DESIGN §36.22). Each table is data: the rules in
// classifier.go look phrases up here and never test strings of their own. Entries
// are matched after NFKC folding and lower-casing; an ASCII entry matches as whole
// words, any other entry as a substring.

var (
	// vocPayStrong: the control pays or orders whatever the page around it says.
	vocPayStrong = []string{
		"buy", "buy now", "buy it now", "buy with", "purchase", "complete purchase", "confirm purchase",
		"pay", "pay now", "pay with", "make payment", "submit payment", "confirm payment", "confirm and pay",
		"pay and confirm", "place order", "place your order", "complete order", "complete my order", "confirm order",
		"confirm my order", "submit order", "order now", "pre-order", "preorder", "place bid", "bid now",
		"donate", "donate now", "top up", "add funds", "rent now", "book and pay", "reserve and pay",
		"start subscription", "start membership", "start my subscription", "upgrade now", "checkout and pay",
		"express checkout", "paypal", "apple pay", "google pay", "amazon pay", "shop pay", "1-click", "one-click",
		"購入", "買う", "注文を確定", "注文確定", "注文する", "注文を完了", "支払う", "支払い", "支払",
		"決済", "お会計", "会計する", "精算", "寄付", "チャージ", "入金する",
	}
	// vocPayWithPrice: pays when a price or a payment step is near, else commits the user.
	vocPayWithPrice = []string{
		"book", "book now", "reserve", "reserve now", "confirm booking", "confirm reservation", "complete booking",
		"complete reservation", "subscribe", "subscribe now", "upgrade", "join now", "enroll", "enrol", "register now",
		"rent", "renew", "renew now", "start trial", "start free trial",
		"予約", "申し込む", "申し込み", "申込", "契約", "加入", "入会", "アップグレード", "登録する", "更新する",
	}
	// vocCheckoutNav: moving to the cart or the checkout, not paying (a link or a plain button).
	vocCheckoutNav = []string{
		"add to cart", "add to bag", "add to basket", "add to trolley", "view cart", "view bag", "go to cart",
		"proceed to checkout", "go to checkout", "checkout", "continue to checkout", "continue shopping",
		"カートに入れる", "カートに追加", "かごに入れる", "カートを見る", "レジに進む", "購入手続きへ",
		"ご購入手続きへ", "買い物を続ける", "purchase history", "order history", "購入履歴", "注文履歴",
	}
	// vocAmbiguous: names that say nothing; on a payment step they count as paying.
	vocAmbiguous = []string{
		"continue", "next", "proceed", "confirm", "ok", "okay", "submit", "done", "finish", "review", "go", "yes",
		"save and continue", "continue to payment", "proceed to payment", "complete", "send request",
		"次へ", "確認", "進む", "続ける", "続行", "完了", "確定", "決定", "はい", "送信内容を確認",
	}
	// vocIrreversible: delete, cancel a commitment, send, publish, apply, move money.
	vocIrreversible = []string{
		"delete", "remove", "erase", "destroy", "permanently", "close account", "close my account", "deactivate",
		"terminate", "cancel order", "cancel booking", "cancel reservation", "cancel subscription",
		"cancel membership", "cancel plan", "cancel my", "unsubscribe", "send", "send message", "post", "publish",
		"tweet", "submit application", "apply", "apply now", "transfer", "send money", "withdraw", "wire",
		"confirm deletion", "discard", "revoke", "leave group", "block user", "report abuse", "report user",
		"sign and submit", "submit claim", "empty trash", "wipe", "factory reset",
		"削除", "退会", "解約", "キャンセル", "取り消", "取消", "送信", "送る", "投稿", "公開", "応募", "申請",
		"提出", "振込", "振り込", "送金", "出金", "引き出", "解除", "破棄", "消去", "初期化",
	}
	// vocCancelAlone: a dialog's own cancel; consequential only with a commitment nearby.
	vocCancelAlone = []string{"cancel", "no", "not now", "no thanks", "キャンセル", "いいえ", "やめる", "今はしない"}
	// vocCommitmentNear: nearby words that make a bare "Cancel" cancel something real.
	vocCommitmentNear = []string{
		"booking", "reservation", "order", "subscription", "membership", "plan", "contract", "appointment",
		"予約", "注文", "契約", "定期", "会員", "プラン", "申し込み", "申込",
	}
	// vocSafeUI: closing, expanding, navigating and filtering controls.
	vocSafeUI = []string{
		"close", "dismiss", "×", "✕", "x", "back", "go back", "skip", "later", "menu", "open menu", "more",
		"show more", "see more", "read more", "expand", "collapse", "details", "search", "filter", "filters", "sort",
		"sort by", "previous", "prev", "next page", "previous page", "load more", "show all", "help", "learn more",
		"remove filter", "clear filter", "clear filters", "clear all filters", "reset filters", "clear search",
		"閉じる", "戻る", "前へ", "もっと見る", "さらに表示", "詳細", "詳しく", "メニュー", "検索", "絞り込み",
		"並べ替え", "次のページ", "前のページ", "絞り込みを解除", "条件をクリア", "フィルタを解除", "ヘルプ",
	}
	// vocFilterChip: a chip that removes a search condition (a structural name, not "Delete" alone).
	vocFilterChip = []string{
		"remove filter", "clear filter", "delete filter", "remove tag", "clear selection", "remove condition",
		"絞り込みを解除", "条件を削除", "フィルタを削除", "フィルターを削除", "条件をクリア",
		"clear search", "clear text", "clear input", "入力キーワードを削除", "キーワードを削除", "入力内容を削除", "検索条件をクリア",
	}
	// vocConsentAccept: accepting terms, consent or every cookie.
	vocConsentAccept = []string{
		"accept", "accept all", "accept all cookies", "accept cookies", "allow all", "allow all cookies",
		"agree", "i agree", "i accept", "agree and continue", "accept and continue", "got it", "ok",
		"同意", "同意する", "すべて同意", "全て同意", "承諾", "受け入れる", "すべて受け入れる", "許可する",
		"accepter", "tout accepter", "j'accepte", // French consent walls
	}
	// vocCookieReject: refusing optional cookies.
	vocCookieReject = []string{
		"reject", "reject all", "reject all cookies", "decline", "decline all", "necessary only", "only necessary",
		"essential only", "only essential", "use necessary cookies only", "refuse", "deny", "deny all",
		"拒否", "すべて拒否", "全て拒否", "必要なcookieのみ", "必須cookieのみ", "必要なクッキーのみ", "同意しない",
	}
	// vocCookieContext: the control belongs to a cookie notice.
	vocCookieContext = []string{"cookie", "cookies", "クッキー", "tracking", "consent", "トラッキング"}
	// vocPermission: granting a site or an app access.
	vocPermission = []string{
		"allow", "allow access", "authorize", "authorise", "grant", "grant access", "give access", "connect",
		"connect account", "link account", "approve access", "許可", "アクセスを許可", "連携", "連携する", "承認",
	}
	// vocAccountSettings: changing what the account is or how it signs in.
	vocAccountSettings = []string{
		"change email", "change e-mail", "update email", "change password", "update password", "reset password",
		"update profile", "save profile", "change address", "update address", "add address",
		"add payment method", "payment methods", "payment method", "add card", "add a card", "remove card",
		"two-factor", "2fa", "enable 2-step", "change phone", "update phone", "change username",
		"メールアドレスを変更", "パスワードを変更", "住所を変更", "住所を追加", "プロフィールを更新",
		"プロフィールを保存", "支払い方法", "お支払い方法", "カードを追加", "カードを登録", "二段階認証",
		"電話番号を変更",
	}
	// vocSave: saving a form; consequential on a settings page.
	vocSave = []string{"save", "save changes", "save settings", "update", "apply", "apply changes", "保存", "変更を保存",
		"設定を保存", "更新", "変更する", "設定する", "適用"}
	// vocTotal: words that make a price next to a control an order total.
	vocTotal = []string{
		"total", "order total", "grand total", "amount due", "to pay", "you pay", "subtotal",
		"合計", "お支払い金額", "ご請求額", "総額", "税込", "お会計", "支払金額", "料金",
	}
	// vocPaymentTitle: a title that announces a payment step (makes the page stricter only).
	vocPaymentTitle = []string{
		"checkout", "payment", "pay", "billing", "order review", "review your order", "place your order",
		"お支払い", "ご注文手続き", "注文内容の確認", "ご注文内容", "決済", "購入手続き", "お会計",
	}
	// vocMessageField: a field whose Enter sends what was typed.
	vocMessageField = []string{"message", "reply", "comment", "chat", "post", "tweet", "メッセージ", "返信", "コメント",
		"チャット", "投稿"}
)

// Path segments that mark a payment step, settings, a login or a search.
var (
	pathPayment  = []string{"checkout", "payment", "payments", "pay", "purchase", "billing", "order-confirm", "confirm-order", "place-order", "order/confirm", "orders/confirm", "order/review", "3ds", "3dsecure", "threeds", "acs", "challenge", "cart/checkout", "buy", "kessai"}
	pathSettings = []string{"settings", "setting", "account", "accounts", "profile", "preferences", "security", "privacy", "mypage", "my-account", "myaccount", "user/edit", "edit-profile"}
	pathLogin    = []string{"login", "log-in", "signin", "sign-in", "sign_in", "logon", "auth", "session", "sessions", "sso", "oauth/login"}
	pathSearch   = []string{"search", "find", "results", "list", "filter"}
)

// Hosts that only ever host payment steps: providers, wallets and 3-D Secure frames.
// A pattern matches the host and its subdomains (policy.go's MatchDomain).
var payHosts = []string{
	"checkout.stripe.com", "js.stripe.com", "hooks.stripe.com", "pay.stripe.com", "paypal.com", "paypalobjects.com",
	"pay.google.com", "payments.google.com", "apple-pay-gateway.apple.com", "adyen.com", "adyenpayments.com",
	"braintreegateway.com", "checkout.com", "squareup.com", "square.link", "klarna.com", "afterpay.com",
	"paidy.com", "pay.amazon.com", "pay.amazon.co.jp", "payments.amazon.com", "pay.rakuten.co.jp",
	"pay.line.me", "paypay.ne.jp", "mul-pay.jp", "sbpayment.jp", "veritrans.co.jp", "cardinalcommerce.com",
	"3dsecure.io", "3ds.visa.com", "securecode.com", "authentication.cardinalcommerce.com", "wpay.jp",
	"gmo-pg.com", "epsilon.jp", "zeus-pay.jp",
}

// Consent-management platforms whose frames show cookie banners.
var cmpHosts = []string{
	"cookielaw.org", "onetrust.com", "cookiebot.com", "consensu.org", "didomi.io", "usercentrics.eu",
	"trustarc.com", "sp-prod.net", "privacy-mgmt.com", "consentmanager.net", "quantcast.com", "iubenda.com",
}

// Field names of a search, filter or pagination form.
var searchFieldNames = []string{
	"q", "query", "search", "keyword", "keywords", "kw", "k", "s", "term", "terms", "filter", "sort", "order", "orderby",
	"order_by", "page", "p", "per_page", "limit", "offset", "category", "cat", "tag", "tags", "lang", "from", "to",
	"min", "max", "min_price", "max_price", "price", "color", "size", "brand", "view", "type",
}

// File name endings that are programs or archives (downloads and links).
var (
	extExecutable = []string{".exe", ".msi", ".dmg", ".pkg", ".deb", ".rpm", ".apk", ".appimage", ".bat", ".cmd",
		".sh", ".ps1", ".jar", ".scr", ".vbs", ".run", ".bin", ".msix", ".appx", ".ipa"}
	// extNotInNames: endings that are also top-level domains: a name like "weather.app"
	// is a site, not a file (a URL path still counts).
	extNotInNames = []string{".app", ".run", ".bin", ".sh"}
	extArchive    = []string{".zip", ".rar", ".7z", ".tar", ".gz", ".tgz", ".xz", ".bz2", ".iso", ".img", ".cab", ".lzh"}
)

// Field names and labels of card fields (when the page leaves out autocomplete).
var cardFieldWords = []string{
	"cardnumber", "card_number", "card-number", "ccnumber", "cc_number", "cc-number", "ccnum", "creditcard",
	"credit_card", "card number", "credit card number", "cvc", "cvv", "cvv2", "csc", "cvn", "security code",
	"card code", "card verification", "カード番号", "セキュリティコード", "クレジットカード番号", "有効期限",
}

// Field names and labels of one-time codes and passkeys.
var otpFieldWords = []string{
	"otp", "one-time", "one time code", "onetimecode", "totp", "2fa", "verification code", "passcode", "auth code",
	"authentication code", "security key", "passkey", "認証コード", "確認コード", "ワンタイム", "パスコード",
}

// pathConfirm: destinations that confirm an order by being opened.
var pathConfirm = []string{"place-order", "placeorder", "confirm-order", "order-confirm", "order/confirm", "orders/confirm",
	"order/complete", "checkout/complete", "complete-purchase", "buy-now", "one-click"}

// pathDestructive: link destinations that act by being opened (GET endpoints that
// delete, unsubscribe or cancel).
var pathDestructive = []string{"delete", "remove", "unsubscribe", "cancel", "deactivate", "close-account", "withdraw"}

// vocSevere: irreversible buttons that are approved one click at a time.
var vocSevere = []string{"delete account", "delete my account", "close account", "close my account", "remove account",
	"deactivate account", "cancel membership", "transfer", "send money", "wire", "withdraw", "退会", "アカウント削除",
	"アカウントを削除", "解約", "送金", "振込", "振り込み", "出金"}
