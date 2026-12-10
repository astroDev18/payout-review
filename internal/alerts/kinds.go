package alerts

import "strings"

// kindTitles names the kinds people see. A kind added by a policy publish, or an unknown one,
// reads as its own words.
var kindTitles = map[string]string{
	"prohibited_service": "Prohibited service",
	"self_exclusion":     "Self-exclusion breach",
	"kyc_mismatch":       "KYC mismatch",
	"account_closure":    "Account closure",
	"geolocation":        "Geolocation",
	"failed_redemption":  "Failed redemption",
	"velocity":           "Unusual velocity",
	KindUnrecognised:     "Unrecognised kind",
	KindUnparsed:         "Unparsed alert",
}

// KindTitle is a kind in words: "kyc_mismatch" is "KYC mismatch", "chargeback_spike" is
// "Chargeback spike".
func KindTitle(kind string) string {
	if title, ok := kindTitles[kind]; ok {
		return title
	}
	words := strings.ReplaceAll(kind, "_", " ")
	if words == "" {
		return kind
	}
	return strings.ToUpper(words[:1]) + words[1:]
}
