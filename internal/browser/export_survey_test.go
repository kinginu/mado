//go:build survey

package browser

// Hooks for the real-site survey (survey_test.go): the classifier's own cookie-notice
// vocabulary, so the survey detects banners the way the rules do.

// SurveyFold is the classifier's text folding.
func SurveyFold(s string) string { return fold(s) }

// SurveyCookieContext reports cookie-notice words in folded text.
func SurveyCookieContext(s string) bool { return mCookieContext.in(s) }

// SurveyCookieReject reports reject or "necessary only" words in a folded label.
func SurveyCookieReject(s string) bool { return mCookieReject.in(s) }

// SurveyConsentAccept reports accept words in a folded label.
func SurveyConsentAccept(s string) bool { return mConsent.in(s) }

// SurveyCMPHost reports a consent platform's host.
func SurveyCMPHost(h string) bool { return hostIn(h, cmpHosts) }
