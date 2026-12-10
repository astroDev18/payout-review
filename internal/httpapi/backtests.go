package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/backtest"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
)

// A backtest may take up to a minute on 50,000 rows, longer than the server's usual deadlines.
const backtestDeadline = 2 * time.Minute

// readParts reads a multipart upload into memory, part by part, refusing anything over the
// limit. It never touches disk: the upload is gone once the response is written.
func readParts(w http.ResponseWriter, r *http.Request, names ...string) (map[string][]byte, error) {
	return readUpload(w, r, names, nil)
}

// readUpload is readParts where the optional parts may be left out.
func readUpload(w http.ResponseWriter, r *http.Request, required, optional []string) (map[string][]byte, error) {
	names := append(append([]string{}, required...), optional...)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(backtestDeadline))
	_ = controller.SetWriteDeadline(time.Now().Add(backtestDeadline))

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, domain.Invalid(domain.Problem{
			Field: "body", Code: "multipart_required", Message: "Send the file as multipart/form-data.",
		})
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(len(names))*backtest.MaxBytes+1<<20)
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, invalidBody(err)
	}
	parts := map[string][]byte{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, tooLargeOr(err)
		}
		name := part.FormName()
		wanted := false
		for _, n := range names {
			wanted = wanted || n == name
		}
		if !wanted {
			_ = part.Close()
			continue
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, io.LimitReader(part, backtest.MaxBytes+1)); err != nil {
			return nil, tooLargeOr(err)
		}
		if buf.Len() > backtest.MaxBytes {
			return nil, domain.Invalid(domain.Problem{
				Field: name, Code: "file_too_large", Message: "Send at most 25 MB per file.",
			})
		}
		parts[name] = buf.Bytes()
	}
	var missing []domain.Problem
	for _, name := range required {
		if _, ok := parts[name]; !ok {
			missing = append(missing, domain.Problem{Field: name, Code: "part_required", Message: "Attach this part."})
		}
	}
	if len(missing) > 0 {
		return nil, domain.Invalid(missing...)
	}
	return parts, nil
}

func tooLargeOr(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return domain.Invalid(domain.Problem{Field: "body", Code: "file_too_large", Message: "Send at most 25 MB per file."})
	}
	return invalidBody(err)
}

func decodeOptions(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return domain.Invalid(domain.Problem{
			Field: "options", Code: "invalid_json", Message: "The options part isn't valid JSON for this endpoint: " + err.Error(),
		})
	}
	return nil
}

// inspectBacktestFile shows a file's columns and decision words for the mapping step.
func (s *Server) inspectBacktestFile(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	parts, err := readParts(w, r, "file")
	if err != nil {
		return err
	}
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "payouts"
	}
	columns, err := backtest.Inspect(parts["file"], kind)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, columns)
	return nil
}

// runBacktest scores past payouts against the current policy, in a read-only transaction, and
// returns the report (or, with ?format=csv, every row's result). Nothing is stored.
func (s *Server) runBacktest(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	parts, err := readParts(w, r, "file", "options")
	if err != nil {
		return err
	}
	var options backtest.Options
	if err := decodeOptions(parts["options"], &options); err != nil {
		return err
	}
	var result backtest.Result
	err = store.InSnapshotTx(r.Context(), s.pool, func(q *db.Queries) error {
		active, err := rules.ActivePolicy(r.Context(), q, "withdrawal", s.policy)
		if err != nil {
			return err
		}
		result, err = backtest.Run(r.Context(), q, parts["file"], options, active, s.now())
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("format") == "csv" {
		body, err := backtest.WriteCSV(result)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="backtest-report.csv"`)
		_, _ = w.Write(body)
		return nil
	}
	writeJSON(w, http.StatusOK, result.Report)
	return nil
}

// runReconciliationBacktest matches a decline report against deposits on file and the
// operator's tracker. Read-only; nothing is stored.
func (s *Server) runReconciliationBacktest(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	parts, err := readParts(w, r, "declines", "tracker", "options")
	if err != nil {
		return err
	}
	var options backtest.ReconcileOptions
	if err := decodeOptions(parts["options"], &options); err != nil {
		return err
	}
	var report backtest.ReconcileReport
	err = store.InSnapshotTx(r.Context(), s.pool, func(q *db.Queries) error {
		var err error
		report, err = backtest.Reconcile(r.Context(), q, parts["declines"], parts["tracker"], options)
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, report)
	return nil
}

// backtestSample serves the sample files that ship with the product, so the demo works before
// a prospect sends any data.
func (s *Server) backtestSample(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	body, ok := backtest.Sample(r.PathValue("name"))
	if !ok {
		return domain.NotFound(domain.Problem{Field: "name", Code: "no_such_sample",
			Message: "Use " + backtest.SampleNames() + "."})
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+r.PathValue("name")+`"`)
	_, _ = w.Write(body)
	return nil
}
