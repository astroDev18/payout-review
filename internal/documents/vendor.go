// Package documents handles document requests: a case that needs proof asks the customer for
// documents through the operator's KYC vendor; the vendor's results come back as references and
// yes/no findings, never the files; a person works a checklist per document and decides; and the
// messages to the customer are drafted from versioned templates and sent only when a person
// presses send. A request past its deadline expires and becomes a task for the risk lead.
package documents

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Kinds of document, and the checks each gets (the document_checklist table holds the same).
var Kinds = []string{"photo_id", "selfie", "proof_of_address", "bank_statement"}

// VendorRequest asks the vendor to collect documents from a customer.
type VendorRequest struct {
	IdempotencyKey uuid.UUID // Same key, same request: created once however often it's sent.
	CustomerID     string
	Kinds          []string
	Deadline       time.Time
}

// VendorResult is one document the customer gave the vendor: its reference and the vendor's
// verdict. There is deliberately no field for the document itself.
type VendorResult struct {
	DocumentRef string          `json:"document_ref"`
	Kind        string          `json:"kind"`
	Result      string          `json:"result"`   // passed, failed, wrong_document
	Findings    map[string]bool `json:"findings"` // The vendor's own checks: name_matches and so on.
	UploadedAt  time.Time       `json:"uploaded_at"`
}

// Link is a short-lived URL to view a document at the vendor. It's fetched each time someone
// opens a document and never stored.
type Link struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// KYCVendor is the operator's identity-verification vendor. One real adapter per pilot; the
// simulator stands in for the demo and tests. Any error means "unknown": nothing is assumed.
type KYCVendor interface {
	Name() string
	CreateRequest(ctx context.Context, r VendorRequest) (vendorRequestID string, err error)
	Results(ctx context.Context, vendorRequestID string) ([]VendorResult, error)
	ViewingLink(ctx context.Context, documentRef string) (Link, error)
}

// SpecimenMarker is printed on every simulated document. Tests search our database and logs for
// it: finding it would mean a document leaked out of the vendor.
const SpecimenMarker = "SPECIMEN DOCUMENT - SIMULATED KYC VENDOR"

// LinkLifetime is how long a viewing link works.
const LinkLifetime = 5 * time.Minute

// VendorSimulator is the demo's KYC vendor. Its requests and results live in the sim_kyc_*
// tables, apart from ours. Its "files" are drawn when viewed, from the reference alone, so no
// document exists anywhere but on the screen of the person viewing it.
type VendorSimulator struct {
	Pool       *pgxpool.Pool
	Now        func() time.Time
	LinkBase   string // Where the demo serves files: e.g. https://host/demo/kyc/files
	LinkSecret []byte // Signs viewing links so they can't be forged or reused after expiry.

	mu   sync.Mutex
	down bool
}

func (v *VendorSimulator) Name() string { return "kyc-simulator" }

func (v *VendorSimulator) SetDown(down bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.down = down
}

func (v *VendorSimulator) Down() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.down
}

var errVendorDown = errors.New("kyc vendor: 503 service unavailable")

func (v *VendorSimulator) CreateRequest(ctx context.Context, r VendorRequest) (string, error) {
	if v.Down() {
		return "", errVendorDown
	}
	var id string
	err := store.InTx(ctx, v.Pool, func(q *db.Queries) error {
		seen, err := store.Optional(q.SimKYCRequestByKey(ctx, r.IdempotencyKey))
		if err != nil || seen != nil {
			if seen != nil {
				id = seen.VendorRequestID
			}
			return err
		}
		id = "kyc_req_" + uuid.NewString()[:12]
		return q.SimKYCInsertRequest(ctx, db.SimKYCInsertRequestParams{
			VendorRequestID: id, IdempotencyKey: r.IdempotencyKey, CustomerID: r.CustomerID, Kinds: r.Kinds, CreatedAt: v.now(),
		})
	})
	return id, err
}

func (v *VendorSimulator) Results(ctx context.Context, vendorRequestID string) ([]VendorResult, error) {
	if v.Down() {
		return nil, errVendorDown
	}
	out := []VendorResult{}
	err := store.InTx(ctx, v.Pool, func(q *db.Queries) error {
		rows, err := q.SimKYCDocuments(ctx, &vendorRequestID)
		for _, row := range rows {
			result := VendorResult{DocumentRef: row.DocumentRef, Kind: row.Kind, Result: row.Result, UploadedAt: row.UploadedAt}
			if err := json.Unmarshal(row.Findings, &result.Findings); err != nil {
				return err
			}
			out = append(out, result)
		}
		return err
	})
	return out, err
}

func (v *VendorSimulator) ViewingLink(ctx context.Context, documentRef string) (Link, error) {
	if v.Down() {
		return Link{}, errVendorDown
	}
	var found bool
	err := store.InTx(ctx, v.Pool, func(q *db.Queries) error {
		doc, err := store.Optional(q.SimKYCDocument(ctx, documentRef))
		found = doc != nil
		return err
	})
	if err != nil {
		return Link{}, err
	}
	if !found {
		return Link{}, fmt.Errorf("kyc vendor: no document %q", documentRef)
	}
	expires := v.now().Add(LinkLifetime)
	exp := strconv.FormatInt(expires.Unix(), 10)
	return Link{URL: fmt.Sprintf("%s/%s?expires=%s&sig=%s", v.LinkBase, documentRef, exp, v.sign(documentRef, exp)), ExpiresAt: expires}, nil
}

// Upload plays the customer giving the vendor a document: for a vendor request, or with none
// (sent by email, then uploaded by the operator's staff). Findings default from the result.
func (v *VendorSimulator) Upload(ctx context.Context, customerID string, vendorRequestID *string, kind, result string, findings map[string]bool) (string, error) {
	switch result {
	case "passed", "failed", "wrong_document":
	default:
		return "", fmt.Errorf("result is passed, failed or wrong_document, not %q", result)
	}
	if findings == nil {
		findings = map[string]bool{}
		for _, check := range []string{"name_matches", "not_expired", "address_matches", "bank_account_matches", "likeness_matches"} {
			findings[check] = result == "passed"
		}
	}
	raw, _ := json.Marshal(findings)
	ref := "kyc_doc_" + uuid.NewString()[:12]
	err := store.InTx(ctx, v.Pool, func(q *db.Queries) error {
		return q.SimKYCInsertDocument(ctx, db.SimKYCInsertDocumentParams{
			DocumentRef: ref, VendorRequestID: vendorRequestID, CustomerID: customerID, Kind: kind,
			Result: result, Findings: raw, UploadedAt: v.now(),
		})
	})
	return ref, err
}

// ServeFile is the vendor's document viewer: a valid, unexpired signed link shows the document.
func (v *VendorSimulator) ServeFile(w http.ResponseWriter, r *http.Request) {
	ref, exp, sig := r.PathValue("ref"), r.URL.Query().Get("expires"), r.URL.Query().Get("sig")
	seconds, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !hmac.Equal([]byte(sig), []byte(v.sign(ref, exp))) {
		http.Error(w, "This link isn't valid.", http.StatusForbidden)
		return
	}
	if v.now().After(time.Unix(seconds, 0)) {
		http.Error(w, "This link has expired. Open the document again from the case to get a fresh one.", http.StatusGone)
		return
	}
	var doc *db.SimKycDocument
	err = store.InTx(r.Context(), v.Pool, func(q *db.Queries) error {
		doc, err = store.Optional(q.SimKYCDocument(r.Context(), ref))
		return err
	})
	if err != nil || doc == nil {
		http.Error(w, "No such document.", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="400" viewBox="0 0 640 400">
<rect width="640" height="400" rx="16" fill="#f4f1fb" stroke="#6d5bd0" stroke-width="3"/>
<text x="32" y="64" font-family="sans-serif" font-size="28" fill="#2b2250">%s</text>
<text x="32" y="112" font-family="sans-serif" font-size="18" fill="#4a4370">Customer %s · reference %s</text>
<text x="32" y="150" font-family="sans-serif" font-size="18" fill="#4a4370">Vendor result: %s</text>
<text x="32" y="360" font-family="sans-serif" font-size="14" fill="#8a84a8">%s</text>
</svg>`, html.EscapeString(kindWords[doc.Kind]), html.EscapeString(doc.CustomerID), html.EscapeString(ref),
		html.EscapeString(doc.Result), SpecimenMarker)
}

func (v *VendorSimulator) sign(ref, exp string) string {
	mac := hmac.New(sha256.New, v.LinkSecret)
	mac.Write([]byte(ref + "|" + exp))
	return hex.EncodeToString(mac.Sum(nil))
}

func (v *VendorSimulator) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now().UTC()
}

var kindWords = map[string]string{
	"photo_id": "Photo ID", "selfie": "Selfie", "proof_of_address": "Proof of address", "bank_statement": "Bank statement",
}
