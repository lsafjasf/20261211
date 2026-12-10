package certsrv

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"time"
)

// RotateRequest is the body of POST /rotate. When CertFile/KeyFile are empty
// the server generates a self-signed demo certificate for the new generation.
type RotateRequest struct {
	GenerationID string `json:"generationId"`
	CertFile     string `json:"certFile,omitempty"`
	KeyFile      string `json:"keyFile,omitempty"`
}

// ControlHandler exposes the operational API:
//
//	GET  /status   – active and retiring generations with retirement deadlines
//	GET  /metrics  – Prometheus text metrics (handshake SLOs, switch latency)
//	POST /rotate   – atomically install a new certificate generation
//	GET  /healthz  – liveness probe
func ControlHandler(manager *Manager, metrics *Metrics) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"activeGeneration": manager.ActiveGeneration(),
			"generations":      manager.Status(),
			"retireTTL":        manager.retireTTL.String(),
			"serverTime":       time.Now().UTC().Format(time.RFC3339),
		})
	})

	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		metrics.WritePrometheus(w)
	})

	mux.HandleFunc("POST /rotate", func(w http.ResponseWriter, r *http.Request) {
		var req RotateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.GenerationID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "generationId is required"})
			return
		}

		cert, err := loadRotationCertificate(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := manager.Rotate(Generation{ID: req.GenerationID, Certificate: cert}); err != nil {
			status := http.StatusConflict
			if err == ErrManagerStopped {
				status = http.StatusServiceUnavailable
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"activeGeneration": manager.ActiveGeneration(),
			"generations":      manager.Status(),
		})
	})

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	return mux
}

func loadRotationCertificate(req RotateRequest) (tls.Certificate, error) {
	if req.CertFile == "" || req.KeyFile == "" {
		return GenerateSelfSigned(req.GenerationID)
	}
	return LoadCertificate(req.CertFile, req.KeyFile)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
