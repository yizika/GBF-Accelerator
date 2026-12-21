package control

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
)

func (c *ControlServer) handleDirectObservations(w http.ResponseWriter, req *http.Request) {
	if c.proxySrv == nil {
		c.sendJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "observations unavailable"})
		return
	}
	query := req.URL.Query()
	window := query.Get("window")
	minutes := 48 * 60
	switch window {
	case "10m":
		minutes = 10
	case "", "48h":
		window = "48h"
	case "7d":
		minutes = 7 * 24 * 60
	default:
		c.sendJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid observation window"})
		return
	}
	switch req.Method {
	case http.MethodGet:
		if query.Get("download") == "1" {
			w.Header().Set("Content-Disposition", `attachment; filename="GBF-observations-`+window+`.json"`)
		}
	case http.MethodPost:
		media, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
		var update struct {
			Enabled *bool `json:"enabled"`
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 256))
		if media != "application/json" || err != nil || json.Unmarshal(body, &update) != nil || update.Enabled == nil {
			c.sendJSON(w, http.StatusBadRequest, map[string]string{"error": "expected enabled boolean"})
			return
		}
		c.proxySrv.SetObservationEnabled(*update.Enabled)
	default:
		c.sendJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	c.sendJSON(w, http.StatusOK, c.proxySrv.DirectObservationReport(minutes, directRegion))
}
