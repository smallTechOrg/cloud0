package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
)

func (d Deps) handleGetAnnotation(w http.ResponseWriter, r *http.Request) *APIError {
	week, aerr := parseWeek(r.PathValue("week"))
	if aerr != nil {
		return aerr
	}
	a, err := store.GetAnnotation(r.Context(), d.Store.DB, week)
	if err != nil {
		return storeErr(err, "No annotation for "+week.String()+".")
	}
	writeJSON(w, http.StatusOK, a)
	return nil
}

func (d Deps) handlePutAnnotation(w http.ResponseWriter, r *http.Request) *APIError {
	week, aerr := parseWeek(r.PathValue("week"))
	if aerr != nil {
		return aerr
	}
	var body struct {
		Body *string `json:"body"`
	}
	if aerr := decodeBody(w, r, &body); aerr != nil {
		return aerr
	}
	if body.Body == nil {
		return ErrInvalidRequest("The body field is required.").WithHint(`Send {"body": "text"}; an empty string deletes the note.`)
	}
	a, aerr := d.saveAnnotation(r.Context(), week, *body.Body)
	if aerr != nil {
		return aerr
	}
	writeJSON(w, http.StatusOK, a)
	return nil
}

// saveAnnotation stores a week's note; an empty (after trimming) body deletes
// it. Shared by PUT /annotations/{week} and the MCP set_week_note tool.
func (d Deps) saveAnnotation(ctx context.Context, week isoweek.Week, body string) (store.Annotation, *APIError) {
	tooLong := func() *APIError {
		return (&APIError{Status: http.StatusBadRequest, Code: "annotation_too_long", Message: "The note is longer than 10,000 characters."}).
			WithHint("Shorten the note to 10,000 characters or fewer.")
	}
	if utf8.RuneCountInString(body) > store.MaxAnnotationLen {
		return store.Annotation{}, tooLong()
	}
	if strings.TrimSpace(body) == "" {
		if err := store.DeleteAnnotation(ctx, d.Store.DB, week); err != nil {
			return store.Annotation{}, ErrInternal(err)
		}
		return store.Annotation{Week: week.String(), Body: ""}, nil
	}
	a, err := store.UpsertAnnotation(ctx, d.Store.DB, week, body, d.now())
	if errors.Is(err, store.ErrAnnotationTooLong) {
		return store.Annotation{}, tooLong()
	}
	if err != nil {
		return store.Annotation{}, ErrInternal(err)
	}
	return a, nil
}
