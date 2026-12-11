package webapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
)

func (s *Server) xrayTemplateRoutes() {
	s.handle("GET /api/xray/templates", s.xrayTemplatesList)
	s.handle("GET /api/xray/templates/{id}", s.xrayTemplateGet)
	s.handle("POST /api/xray/templates/check", s.xrayTemplateCheck)
	s.handle("POST /api/xray/templates", s.xrayTemplateCreate)
	s.handle("PUT /api/xray/templates/{id}", s.xrayTemplateSave)
	s.handle("DELETE /api/xray/templates/{id}", s.xrayTemplateDelete)
	s.handle("GET /api/xray/templates/{id}/update-nodes", s.xrayTemplateFleetPreview)
	s.handle("POST /api/xray/templates/{id}/update-nodes", s.xrayTemplateFleetUpdate)
	s.handle("POST /api/xray/analyze", s.xrayAnalyze)

	s.handle("GET /api/nodes/{id}/xray-config", s.nodeXrayConfigGet)
	s.handle("POST /api/nodes/{id}/xray-config/preview", s.nodeXrayConfigPreview)
	s.handle("POST /api/nodes/{id}/xray-config/apply", s.nodeXrayConfigApply)
	s.handle("POST /api/inbounds/{id}/rekey", s.inboundRekey)
	s.handle("PATCH /api/inbounds/{id}/binding", s.inboundBindingSave)
}

func (s *Server) xrayTemplatesList(r *http.Request) (any, error) {
	list, err := s.svc.XrayTemplates(r.Context())
	if err != nil {
		return nil, err
	}
	return localize(r, list, "title", "summary"), nil
}

func (s *Server) xrayTemplateGet(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	item, err := s.svc.GetXrayTemplate(r.Context(), id)
	if err != nil {
		return nil, err
	}
	return localize(r, item, "title", "summary"), nil
}

func (s *Server) xrayTemplateCheck(r *http.Request) (any, error) {
	var in service.XrayTemplateInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	res, err := s.svc.CheckXrayTemplate(r.Context(), in)
	if err != nil {
		lang := i18n.FromRequest(r)
		msg := strings.TrimPrefix(i18n.Error(lang, err), service.ErrInvalid.Error()+": ")
		return map[string]any{"ok": false, "error": i18n.T(lang, msg)}, nil
	}
	xrayTested := false
	var xrayErr string
	if len(res.RuleProblems) == 0 && len(res.RawXrayTest) > 0 {
		if tErr, tested := s.testCompiledXrayWithPlaceholders(r.Context(), res.RawXrayTest); tested {
			xrayTested = true
			if tErr != nil {
				xrayErr = tErr.Error()
			}
		}
	}
	return map[string]any{
		"ok":           len(res.RuleProblems) == 0 && xrayErr == "",
		"error":        xrayErr,
		"tested":       xrayTested,
		"needs":        res.Needs,
		"tokens":       res.Tokens,
		"inbounds":     res.Inbounds,
		"sampleXray":   res.SampleXray,
		"sampleNginx":  res.SampleNginx,
		"warnings":     res.Warnings,
		"ruleProblems": res.RuleProblems,
	}, nil
}

func (s *Server) xrayTemplateCreate(r *http.Request) (any, error) {
	var in service.XrayTemplateInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if chk, err := s.svc.CheckXrayTemplate(r.Context(), in); err == nil && len(chk.RuleProblems) == 0 && len(chk.RawXrayTest) > 0 {
		if tErr, _ := s.testCompiledXrayWithPlaceholders(r.Context(), chk.RawXrayTest); tErr != nil {
			return nil, badRequest("Xray не принял конфиг: " + tErr.Error())
		}
	}
	return s.svc.SaveXrayTemplate(r.Context(), actor(r), in.ID, in, true)
}

func (s *Server) xrayTemplateSave(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	var in service.XrayTemplateInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if chk, err := s.svc.CheckXrayTemplate(r.Context(), in); err == nil && len(chk.RuleProblems) == 0 && len(chk.RawXrayTest) > 0 {
		if tErr, _ := s.testCompiledXrayWithPlaceholders(r.Context(), chk.RawXrayTest); tErr != nil {
			return nil, badRequest("Xray не принял конфиг: " + tErr.Error())
		}
	}
	return s.svc.SaveXrayTemplate(r.Context(), actor(r), id, in, false)
}

func (s *Server) xrayTemplateDelete(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	return nil, s.svc.DeleteXrayTemplate(r.Context(), actor(r), id)
}

func (s *Server) xrayTemplateFleetPreview(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	return s.svc.PreviewTemplateFleetUpdate(r.Context(), id)
}

func (s *Server) xrayTemplateFleetUpdate(r *http.Request) (any, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	var in struct {
		NodeIDs          []int64 `json:"nodeIds"`
		OverwriteNodeIDs []int64 `json:"overwriteNodeIds"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return nil, err
		}
	}
	return s.svc.UpdateNodesFromTemplate(r.Context(), actor(r), id, in.NodeIDs, in.OverwriteNodeIDs)
}

func (s *Server) xrayAnalyze(r *http.Request) (any, error) {
	var in struct {
		Raw         string `json:"raw"`
		ForTemplate bool   `json:"forTemplate"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return s.svc.AnalyzeXrayConfig(r.Context(), in.Raw, in.ForTemplate)
}

func (s *Server) nodeXrayConfigGet(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	includeSecrets := r.URL.Query().Get("secrets") == "1"
	res, err := s.svc.GetNodeXrayConfig(r.Context(), id, includeSecrets)
	if err != nil {
		return nil, err
	}
	return localize(r, res, "templateTitle", "templateTitles"), nil
}

func (s *Server) nodeXrayConfigPreview(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in service.NodeConfigApplyInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	includeSecrets := r.URL.Query().Get("secrets") == "1"
	res, err := s.svc.PreviewNodeConfigApply(r.Context(), id, in, includeSecrets)
	if err != nil {
		return nil, err
	}
	if len(res.RuleProblems) == 0 && len(res.RawXrayForTest) > 0 {
		if tErr, _ := s.testCompiledXrayWithPlaceholders(r.Context(), res.RawXrayForTest); tErr != nil {
			res.Problems = append(res.Problems, "xray: "+tErr.Error())
		}
	}
	return localize(r, res, "templateTitle"), nil
}

func (s *Server) nodeXrayConfigApply(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in service.NodeConfigApplyInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if preview, pErr := s.svc.PreviewNodeConfigApply(r.Context(), id, in, true); pErr == nil && len(preview.RuleProblems) == 0 && len(preview.RawXrayForTest) > 0 {
		if tErr, _ := s.testCompiledXrayWithPlaceholders(r.Context(), preview.RawXrayForTest); tErr != nil {
			return nil, badRequest("Xray не принял конфиг: " + tErr.Error())
		}
	}
	res, err := s.svc.ApplyNodeConfig(r.Context(), actor(r), id, in)
	if err != nil {
		return nil, err
	}
	if s.cfg.NodeAction != nil {
		_, _ = s.cfg.NodeAction(r.Context(), id, "resync")
	}
	return localize(r, res, "templateTitle", "templateTitles"), nil
}

func (s *Server) inboundRekey(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return nil, s.svc.RegenerateNodeInboundKeys(r.Context(), actor(r), id)
}

func (s *Server) inboundBindingSave(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Enabled         *bool          `json:"enabled"`
		ListenAddressID *int64         `json:"listenAddressId"`
		EgressAddressID *int64         `json:"egressAddressId"`
		ClearAddresses  bool           `json:"clearAddresses"`
		PortOverride    *int           `json:"portOverride"`
		Host            map[string]any `json:"host"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Enabled != nil || in.ListenAddressID != nil || in.EgressAddressID != nil || in.ClearAddresses || in.PortOverride != nil {
		if err := s.svc.SetNodeInboundBinding(r.Context(), actor(r), id, in.Enabled, in.ListenAddressID, in.EgressAddressID, in.ClearAddresses, in.PortOverride); err != nil {
			return nil, err
		}
	}
	if in.Host != nil {
		if err := s.svc.SetHostOverride(r.Context(), actor(r), id, in.Host); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// testCompiledXrayWithPlaceholders resolves node-local vynel:cert:, vynel:key:, and vynel:decoy:
// placeholders into a temporary directory before running s.cfg.XrayTest (`xray run -test`).
func (s *Server) testCompiledXrayWithPlaceholders(ctx context.Context, raw []byte) (error, bool) {
	if s.cfg.XrayTest == nil {
		return nil, false
	}
	if !strings.Contains(string(raw), "vynel:") {
		return s.cfg.XrayTest(ctx, raw), true
	}
	tmpDir, err := os.MkdirTemp("", "vynel-xray-test-*")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(tmpDir)

	certPath := filepath.Join(tmpDir, "cert.pem")
	keyPath := filepath.Join(tmpDir, "key.pem")
	decoyDir := filepath.Join(tmpDir, "decoy")
	if err := os.MkdirAll(decoyDir, 0o700); err != nil {
		return nil, false
	}
	_ = os.WriteFile(filepath.Join(decoyDir, "index.html"), []byte("<!doctype html><title>ok</title>"), 0o600)
	if err := writeTempSelfSignedCert(certPath, keyPath); err != nil {
		return nil, false
	}

	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return s.cfg.XrayTest(ctx, raw), true
	}
	var rewrite func(v any) any
	rewrite = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for k, elem := range x {
				x[k] = rewrite(elem)
			}
			return x
		case []any:
			for i, elem := range x {
				x[i] = rewrite(elem)
			}
			return x
		case string:
			switch {
			case strings.HasPrefix(x, "vynel:cert:"):
				return certPath
			case strings.HasPrefix(x, "vynel:key:"):
				return keyPath
			case strings.HasPrefix(x, "vynel:decoy:"):
				return decoyDir
			}
			return x
		}
		return v
	}
	rewritten, err := json.Marshal(rewrite(doc))
	if err != nil {
		return s.cfg.XrayTest(ctx, raw), true
	}
	return s.cfg.XrayTest(ctx, rewritten), true
}

func writeTempSelfSignedCert(certFile, keyFile string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com", "nl.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	certOut := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	keyOut := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})
	if err := os.WriteFile(certFile, certOut, 0o600); err != nil {
		return err
	}
	return os.WriteFile(keyFile, keyOut, 0o600)
}
