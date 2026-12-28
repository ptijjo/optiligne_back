package networks

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

const maxPublicationBodyBytes = 8 * 1024

// Reject ambiguous top-level duplicate fields, unknown fields, non-object
// bodies and trailing JSON. Publication command DTOs use scalar fields.
func decodePublicationJSON(c *gin.Context, destination any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPublicationBodyBytes)
	data, err := io.ReadAll(c.Request.Body)
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		response.Error(c, http.StatusRequestEntityTooLarge, "request_too_large", "Le corps de la requête est trop volumineux.")
		return false
	}
	if err != nil || !utf8.Valid(data) || !validPublicationJSONObject(data) {
		response.Error(c, http.StatusBadRequest, "invalid_request", "Corps JSON invalide.")
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		response.Error(c, http.StatusBadRequest, "invalid_request", "Corps JSON invalide.")
		return false
	}
	return true
}

func validPublicationJSONObject(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		key = strings.ToLower(key)
		if seen[key] {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return false
	}
	_, err = decoder.Token()
	return errors.Is(err, io.EOF)
}

func publicationNoQuery(c *gin.Context) bool {
	if c.Request.URL.RawQuery != "" {
		response.Error(c, http.StatusBadRequest, "invalid_request", "Paramètres de requête non autorisés.")
		return false
	}
	return true
}
