package demo

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// documentRoutes play the customer at the KYC vendor (uploading the right document, a failing
// one or the wrong one), the vendor and helpdesk going down, and the vendor's document viewer.
func (o Options) documentRoutes(mux *http.ServeMux) {
	if o.KYC == nil {
		return
	}
	mux.HandleFunc("GET /demo/kyc/files/{ref}", o.KYC.ServeFile)
	mux.HandleFunc("GET /demo/kyc", func(w http.ResponseWriter, r *http.Request) {
		var requests []db.SimKycRequest
		var tickets []db.SimHelpdeskTicket
		err := store.InTx(r.Context(), o.Pool, func(q *db.Queries) error {
			var err error
			if requests, err = q.SimKYCListRequests(r.Context()); err != nil {
				return err
			}
			tickets, err = q.SimHelpdeskTickets(r.Context())
			return err
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		type ticket struct {
			TicketID   string `json:"ticket_id"`
			CustomerID string `json:"customer_id"`
			Subject    string `json:"subject"`
			Body       string `json:"body"`
		}
		type request struct {
			VendorRequestID string   `json:"vendor_request_id"`
			CustomerID      string   `json:"customer_id"`
			Kinds           []string `json:"kinds"`
		}
		out := map[string]any{"vendor_down": o.KYC.Down(), "helpdesk_down": o.Helpdesk != nil && o.Helpdesk.Down(),
			"requests": []request{}, "tickets": []ticket{}}
		rs, ts := []request{}, []ticket{}
		for _, r := range requests {
			rs = append(rs, request{r.VendorRequestID, r.CustomerID, r.Kinds})
		}
		for _, t := range tickets {
			ts = append(ts, ticket{t.TicketID, t.CustomerID, t.Subject, t.Body})
		}
		out["requests"], out["tickets"] = rs, ts
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /demo/kyc/upload", o.playUpload)
	// Fast-forward one request to just past its deadline, so the demo shows expiry without
	// waiting days. Only a request the vendor has (a deadline is running) can be moved.
	mux.HandleFunc("POST /demo/kyc/requests/{id}/deadline-passed", func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			http.Error(w, "use a request UUID", http.StatusUnprocessableEntity)
			return
		}
		tag, err := o.Pool.Exec(r.Context(), `UPDATE document_requests SET deadline = now() - interval '1 second'
			WHERE id = $1 AND vendor_state = 'created' AND deadline IS NOT NULL`, id)
		if err != nil || tag.RowsAffected() != 1 {
			http.Error(w, "no request with a running deadline", http.StatusNotFound)
			return
		}
		o.Documents.Kick()
		writeJSON(w, http.StatusOK, map[string]string{"request_id": id.String()})
	})
	mux.HandleFunc("POST /demo/kyc/down", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Vendor   *bool `json:"vendor"`
			Helpdesk *bool `json:"helpdesk"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
			return
		}
		if body.Vendor != nil {
			o.KYC.SetDown(*body.Vendor)
		}
		if body.Helpdesk != nil && o.Helpdesk != nil {
			o.Helpdesk.SetDown(*body.Helpdesk)
		}
		o.Documents.Kick()
		writeJSON(w, http.StatusOK, map[string]bool{"vendor_down": o.KYC.Down(), "helpdesk_down": o.Helpdesk != nil && o.Helpdesk.Down()})
	})
}

// playedUpload is the customer giving the vendor one document. With no vendor request it's a
// document sent by email and uploaded by the operator's staff: the answer's reference is what a
// reviewer attaches by hand.
type playedUpload struct {
	VendorRequestID *string `json:"vendor_request_id"`
	CustomerID      string  `json:"customer_id"`
	Kind            string  `json:"kind"`
	Result          string  `json:"result"` // passed, failed, wrong_document
}

func (o Options) playUpload(w http.ResponseWriter, r *http.Request) {
	var played playedUpload
	if err := json.NewDecoder(r.Body).Decode(&played); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	if played.Result == "" {
		played.Result = "passed"
	}
	if played.VendorRequestID != nil {
		err := store.InTx(r.Context(), o.Pool, func(q *db.Queries) error {
			req, err := q.SimKYCRequest(r.Context(), *played.VendorRequestID)
			played.CustomerID = req.CustomerID
			return err
		})
		if err != nil {
			http.Error(w, "no such vendor request", http.StatusNotFound)
			return
		}
	}
	ref, err := o.KYC.Upload(r.Context(), played.CustomerID, played.VendorRequestID, played.Kind, played.Result, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	o.Documents.Kick() // The worker collects the result now rather than in a few seconds.
	writeJSON(w, http.StatusOK, map[string]any{"document_ref": ref, "upload_id": uuid.NewString()[:8]})
}
