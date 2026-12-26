package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vyto4ka/vynel/internal/decoy"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// InstallTokenTTL is how long a node install token stays valid (docs/ARCHITECTURE.md §6.1).
const InstallTokenTTL = 24 * time.Hour

var codeRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}$`)

// countryRe is a two-letter country code.
var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

// PendingNodeName names a node created without a name and country; the node replaces it with
// its country's name when it joins (LearnNodeCountry).
const PendingNodeName = "Новый сервер"

// pendingCodeRe matches the codes picked for a node without a country (N, N2, …).
var pendingCodeRe = regexp.MustCompile(`^N[0-9]*$`)

// NodeInput creates or edits a node.
type NodeInput struct {
	Name      string
	Code      string // optional; derived from Country
	Country   string // ISO alpha-2
	Domain    string
	DecoyPath *string // nil = keep existing on update; empty string clears custom decoy
	Local     bool
	Manual    bool // the panel manages only Xray; nginx and the network are the admin's
}

func validateNodeDecoyPath(raw string, local bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if local {
		cleaned, _, err := decoy.CheckCustomPath(raw)
		if err != nil {
			return "", invalid("путь к заглушке должен быть абсолютным путём к существующему HTML-файлу или папке с index.html")
		}
		return cleaned, nil
	}
	cleaned, err := decoy.ValidateCustomPath(raw)
	if err != nil {
		return "", invalid("decoy_path: %v", err)
	}
	return cleaned, nil
}

// CreateNode adds a node and returns it with a fresh install token (shown once).
func (s *Service) CreateNode(ctx context.Context, actor Actor, in NodeInput) (*store.Node, string, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	in.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	if in.Country != "" && !countryRe.MatchString(in.Country) {
		return nil, "", invalid("country must be a 2-letter code")
	}
	var decoyPath string
	if in.DecoyPath != nil {
		var err error
		if decoyPath, err = validateNodeDecoyPath(*in.DecoyPath, in.Local); err != nil {
			return nil, "", err
		}
	}
	if in.Name == "" {
		in.Name = xrayconf.CountryName(in.Country)
		if in.Name == "" {
			in.Name = PendingNodeName
		}
	}
	n := &store.Node{Name: in.Name, Country: in.Country, Domain: strings.ToLower(strings.TrimSpace(in.Domain)), DecoyPath: decoyPath, Local: in.Local, Manual: in.Manual, Enabled: true}
	var token string
	err := s.mutate(ctx, change{actor: actor, action: "node.create", entity: "node", entityID: idOf(&n.ID), event: EvNodeChanged, diff: in},
		func(q store.DBTX) error {
			code, err := s.pickNodeCode(ctx, q, in.Code, in.Country)
			if err != nil {
				return err
			}
			n.Code = code
			if err := store.CreateNode(ctx, q, n); err != nil {
				return err
			}
			token, err = s.newInstallToken(ctx, q, n.ID)
			return err
		})
	if err != nil {
		return nil, "", err
	}
	return n, token, nil
}

func (s *Service) pickNodeCode(ctx context.Context, q store.DBTX, want, country string) (string, error) {
	if want != "" {
		if !codeRe.MatchString(want) {
			return "", invalid("node code must be 1-10 latin letters/digits starting with a letter")
		}
		if _, err := store.GetNodeByCode(ctx, q, want); err == nil {
			return "", fmt.Errorf("%w: node code %s", ErrConflict, want)
		}
		return want, nil
	}
	base := country
	if base == "" {
		base = "N"
	}
	for i := 1; i < 1000; i++ {
		code := base
		if i > 1 {
			code = fmt.Sprintf("%s%d", base, i)
		}
		if _, err := store.GetNodeByCode(ctx, q, code); errors.Is(err, store.ErrNotFound) {
			return code, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("no free node code for %s", base)
}

// UpdateNode edits a node.
func (s *Service) UpdateNode(ctx context.Context, actor Actor, id int64, in NodeInput, enabled bool) (*store.Node, error) {
	var n *store.Node
	err := s.mutate(ctx, change{actor: actor, action: "node.update", entity: "node", entityID: func() int64 { return id }, event: EvNodeChanged, diff: in},
		func(q store.DBTX) error {
			var err error
			if n, err = store.GetNode(ctx, q, id); err != nil {
				return err
			}
			if in.Name != "" {
				n.Name = strings.TrimSpace(in.Name)
			}
			if in.Code != "" && strings.ToUpper(in.Code) != n.Code {
				if n.Code, err = s.pickNodeCode(ctx, q, strings.ToUpper(in.Code), ""); err != nil {
					return err
				}
			}
			if in.Country != "" {
				n.Country = strings.ToUpper(in.Country)
			}
			n.Domain = strings.ToLower(strings.TrimSpace(in.Domain))
			if in.DecoyPath != nil {
				cleaned, err := validateNodeDecoyPath(*in.DecoyPath, n.Local)
				if err != nil {
					return err
				}
				n.DecoyPath = cleaned
			}
			n.Manual = in.Manual
			if enabled && !n.Enabled {
				if err := nodeSwitchedOn(ctx, q, id); err != nil {
					return err
				}
			}
			if !enabled && n.Enabled {
				if _, err := store.CloseAllOpenNodeOutages(ctx, q, id, s.now().Unix(), store.OutageFull, nil, nil); err != nil {
					return err
				}
			}
			n.Enabled = enabled
			return store.UpdateNode(ctx, q, n)
		})
	return n, err
}

// LocalDecoyPath returns the validated custom decoy path configured on the panel's local node,
// or "" when there is no local node or its custom decoy path is empty/invalid.
func (s *Service) LocalDecoyPath(ctx context.Context) string {
	n, err := store.GetLocalNode(ctx, s.st.DB)
	if err != nil || n.DecoyPath == "" {
		return ""
	}
	cleaned, err := decoy.ValidateCustomPath(n.DecoyPath)
	if err != nil {
		return ""
	}
	return cleaned
}

// EffectiveSubDecoyPath returns the custom decoy path for the subscription domain: the local
// node's DecoyPath first, falling back to the legacy sub.decoy_path setting.
func (s *Service) EffectiveSubDecoyPath(ctx context.Context) string {
	if p := s.LocalDecoyPath(ctx); p != "" {
		return p
	}
	raw, _ := s.Setting(ctx, SettingSubDecoyPath, "")
	cleaned, err := decoy.ValidateCustomPath(raw)
	if err != nil {
		return ""
	}
	return cleaned
}

// EffectiveWebDecoyPath returns the custom decoy path for the panel domain: the local node's
// DecoyPath first, falling back to legacy web.decoy_path / sub.decoy_path settings.
func (s *Service) EffectiveWebDecoyPath(ctx context.Context) string {
	if p := s.LocalDecoyPath(ctx); p != "" {
		return p
	}
	for _, key := range []string{SettingWebDecoyPath, SettingSubDecoyPath} {
		raw, _ := s.Setting(ctx, key, "")
		if cleaned, err := decoy.ValidateCustomPath(raw); err == nil && cleaned != "" {
			return cleaned
		}
	}
	return ""
}

// DeleteNode removes a node, its inbounds and the access rules pointing at them.
func (s *Service) DeleteNode(ctx context.Context, actor Actor, id int64) error {
	diff := map[string]string{}
	return s.mutate(ctx, change{actor: actor, action: "node.delete", entity: "node", entityID: func() int64 { return id }, event: EvNodeDeleted, diff: diff},
		func(q store.DBTX) error {
			if n, err := store.GetNode(ctx, q, id); err == nil {
				diff["code"], diff["name"] = n.Code, n.Name // the event says which node went
			}
			inbounds, err := store.ListNodeInbounds(ctx, q, id, 0)
			if err != nil {
				return err
			}
			for _, ni := range inbounds {
				if err := store.DeleteAccessRulesByRef(ctx, q, store.AccessNodeInbound, ni.ID); err != nil {
					return err
				}
			}
			if err := store.DeleteAccessRulesByRef(ctx, q, store.AccessNode, id); err != nil {
				return err
			}
			if err := store.DeleteAccessRulesByRef(ctx, q, store.AccessNodeExclude, id); err != nil {
				return err
			}
			_, _ = q.ExecContext(ctx, `DELETE FROM grants WHERE kind=? AND ref_id=?`, store.GrantNode, id)
			_, _ = q.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, nodeInventoryKey(id))
			return store.DeleteNode(ctx, q, id)
		})
}

// ReissueInstallToken revokes the node's certificate and returns a new install token.
func (s *Service) ReissueInstallToken(ctx context.Context, actor Actor, nodeID int64) (string, error) {
	var token string
	err := s.mutate(ctx, change{actor: actor, action: "node.reissue_token", entity: "node", entityID: func() int64 { return nodeID }, event: EvNodeChanged},
		func(q store.DBTX) error {
			if _, err := store.GetNode(ctx, q, nodeID); err != nil {
				return err
			}
			if err := store.SetNodeCert(ctx, q, nodeID, ""); err != nil {
				return err
			}
			var err error
			token, err = s.newInstallToken(ctx, q, nodeID)
			return err
		})
	return token, err
}

// RevokeNode revokes the node's mTLS certificate, drops unused install tokens and clears
// remembered gateway peer IPs without issuing a replacement token (compromise response).
func (s *Service) RevokeNode(ctx context.Context, actor Actor, nodeID int64, disable bool) error {
	return s.mutate(ctx, change{
		actor: actor, action: "node.revoke", entity: "node",
		entityID: func() int64 { return nodeID }, event: EvNodeChanged,
		diff: map[string]bool{"disable": disable},
	}, func(q store.DBTX) error {
		n, err := store.GetNode(ctx, q, nodeID)
		if err != nil {
			return err
		}
		if n.Local {
			return invalid("cannot revoke the panel's local node")
		}
		return store.RevokeNodeCredentials(ctx, q, nodeID, disable)
	})
}

func (s *Service) newInstallToken(ctx context.Context, q store.DBTX, nodeID int64) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	return token, store.CreateInstallToken(ctx, q, nodeID, HashToken(token), s.now().Add(InstallTokenTTL).Unix())
}

// HashToken is how secrets are stored (sha256 hex).
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ConsumeInstallToken validates a one-time install token and binds certSerial to its node.
// sign is called inside the transaction with the node to produce the certificate serial,
// so a failed signature leaves the token unused.
func (s *Service) ConsumeInstallToken(ctx context.Context, token string, sign func(*store.Node) (serial string, err error)) (*store.Node, error) {
	var node *store.Node
	err := s.mutate(ctx, change{actor: ActorSystem, action: "node.join", entity: "node", entityID: func() int64 { return node.ID }, event: EvNodeChanged},
		func(q store.DBTX) error {
			t, err := store.GetInstallToken(ctx, q, HashToken(token))
			if errors.Is(err, store.ErrNotFound) {
				return invalid("unknown install token")
			} else if err != nil {
				return err
			}
			if t.UsedAt != nil {
				return invalid("install token already used")
			}
			if s.now().Unix() > t.ExpiresAt {
				return invalid("install token expired")
			}
			if node, err = store.GetNode(ctx, q, t.NodeID); err != nil {
				return err
			}
			if err := store.MarkInstallTokenUsed(ctx, q, t.ID); err != nil {
				return err
			}
			serial, err := sign(node)
			if err != nil {
				return err
			}
			node.CertSerial = serial
			return store.SetNodeCert(ctx, q, node.ID, serial)
		})
	if err != nil {
		return nil, err
	}
	return node, nil
}

// LearnNodeCountry fills in what the admin left for the node to tell when it joins: the country
// (flag), the name and, when the code was only a placeholder (N, N2), a code from the country with
// the inbound tags that were built from it. A node that already has a country is left as is.
func (s *Service) LearnNodeCountry(ctx context.Context, nodeID int64, cc string) error {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	if !countryRe.MatchString(cc) {
		return nil
	}
	return s.mutate(ctx, change{actor: ActorSystem, action: "node.country", entity: "node", entityID: func() int64 { return nodeID }, event: EvNodeChanged, diff: map[string]string{"country": cc}},
		func(q store.DBTX) error {
			n, err := store.GetNode(ctx, q, nodeID)
			if err != nil {
				return err
			}
			if n.Country != "" {
				return nil
			}
			n.Country = cc
			if n.Name == PendingNodeName {
				if n.Name = xrayconf.CountryName(cc); n.Name == "" {
					n.Name = cc
				}
			}
			if pendingCodeRe.MatchString(n.Code) {
				old := n.Code
				if n.Code, err = s.pickNodeCode(ctx, q, "", cc); err != nil {
					return err
				}
				if err := s.retagNode(ctx, q, n, old); err != nil {
					return err
				}
			}
			return store.UpdateNode(ctx, q, n)
		})
}

// retagNode renames the node's inbounds whose tag came from its profile's pattern with the old code.
func (s *Service) retagNode(ctx context.Context, q store.DBTX, n *store.Node, oldCode string) error {
	inbounds, err := store.ListNodeInbounds(ctx, q, n.ID, 0)
	if err != nil {
		return err
	}
	for _, ni := range inbounds {
		if ni.ProfileID == 0 {
			continue
		}
		p, err := store.GetProfile(ctx, q, ni.ProfileID)
		if err != nil {
			return err
		}
		was := strings.NewReplacer("${NODE_CODE}", oldCode, "${NODE_COUNTRY}", "").Replace(p.TagPattern)
		if ni.Tag != was && !strings.HasPrefix(ni.Tag, was+"_") {
			continue
		}
		if ni.Tag, err = s.pickTag(ctx, q, "", p, n); err != nil {
			return err
		}
		if err := store.UpdateNodeInbound(ctx, q, ni); err != nil {
			return err
		}
	}
	return nil
}

// ReportedAddress is an address the agent found on the node's interfaces.
type ReportedAddress struct {
	IP        string
	Interface string
	Primary   bool
}

// SyncAddresses records the addresses an agent reports. Private addresses are kept (a node behind
// NAT listens on them); loopback and link-local ones are skipped. Addresses added by hand that the
// agent does not see stay, flagged on_interface=false (docs/INBOUNDS.md §2.2).
func (s *Service) SyncAddresses(ctx context.Context, nodeID int64, reported []ReportedAddress) error {
	if paused, err := store.WritesPaused(ctx, s.st.DB); err != nil || paused {
		return err
	}
	changed := false
	err := s.st.Tx(ctx, func(q store.DBTX) error {
		before, err := store.ListAddresses(ctx, q, nodeID)
		if err != nil {
			return err
		}
		present := make([]int64, 0, len(reported))
		var primary []int64
		for _, r := range reported {
			ip := net.ParseIP(r.IP)
			if ip == nil || !ip.IsGlobalUnicast() {
				continue
			}
			a := &store.Address{NodeID: nodeID, IP: ip.String(), Family: family(ip), Interface: r.Interface, OnInterface: true, IsPrimary: r.Primary}
			if err := store.UpsertAddress(ctx, q, a); err != nil {
				return err
			}
			present = append(present, a.ID)
			if r.Primary {
				primary = append(primary, a.ID)
			}
		}
		if err := store.MarkAddressesMissing(ctx, q, nodeID, present); err != nil {
			return err
		}
		for _, id := range primary {
			if _, err := q.ExecContext(ctx, `UPDATE node_addresses SET is_primary=1 WHERE id=?`, id); err != nil {
				return err
			}
		}
		after, err := store.ListAddresses(ctx, q, nodeID)
		if err != nil {
			return err
		}
		changed = !slices.EqualFunc(before, after, func(a, b *store.Address) bool { return *a == *b })
		if changed {
			return store.AddEvent(ctx, q, EvNodeChanged, nodeID, nil)
		}
		return nil
	})
	if err == nil && changed {
		s.changed()
	}
	return err
}

// AddAddress registers an address by hand (e.g. before it is configured on the interface).
func (s *Service) AddAddress(ctx context.Context, actor Actor, nodeID int64, ipStr, label string) (*store.Address, error) {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return nil, invalid("%q is not an IP address", ipStr)
	}
	a := &store.Address{NodeID: nodeID, IP: ip.String(), Family: family(ip), Label: label}
	err := s.mutate(ctx, change{actor: actor, action: "address.add", entity: "node", entityID: func() int64 { return nodeID }, event: EvNodeChanged, diff: map[string]string{"ip": a.IP}},
		func(q store.DBTX) error {
			if _, err := store.GetNode(ctx, q, nodeID); err != nil {
				return err
			}
			return store.UpsertAddress(ctx, q, a)
		})
	return a, err
}

func family(ip net.IP) string {
	if ip.To4() != nil {
		return "v4"
	}
	return "v6"
}

// Nodes lists nodes.
func (s *Service) Nodes(ctx context.Context) ([]*store.Node, error) {
	return store.ListNodes(ctx, s.st.DB)
}

// Node loads a node by id.
func (s *Service) Node(ctx context.Context, id int64) (*store.Node, error) {
	return store.GetNode(ctx, s.st.DB, id)
}

// NodeByCertSerial loads a node by its client certificate serial number.
func (s *Service) NodeByCertSerial(ctx context.Context, serial string) (*store.Node, error) {
	return store.GetNodeByCertSerial(ctx, s.st.DB, serial)
}

// RecordNodePeerIP atomically records an address a node connected from.
func (s *Service) RecordNodePeerIP(ctx context.Context, nodeID int64, ip string) error {
	return s.st.Tx(ctx, func(q store.DBTX) error {
		return store.AddNodePeerIP(ctx, q, nodeID, ip)
	})
}

// LastAPIEventID returns the highest recorded public API event id.
func (s *Service) LastAPIEventID(ctx context.Context) (int64, error) {
	return store.LastAPIEventID(ctx, s.st.DB)
}

// ListAPIEvents returns public API events after the given cursor.
func (s *Service) ListAPIEvents(ctx context.Context, after int64, types []string, limit int) ([]*store.APIEvent, error) {
	return store.ListAPIEvents(ctx, s.st.DB, after, types, limit)
}

// NodeActions are the admin actions on a node (the panel's «Действия» menu).
var NodeActions = map[string]string{
	"xray": "перезапустить Xray", "caddy": "перезапустить веб-сервер", "resync": "отправить конфиг заново",
	"service": "перезапустить службу vynel", "reboot": "перезагрузить сервер", "update": "обновить vynel, Xray и nginx",
	"certs": "перевыпустить сертификаты",
}

// LogNodeAction records an admin action on a node in the audit log.
func (s *Service) LogNodeAction(ctx context.Context, actor Actor, nodeID int64, action, result string) error {
	if _, ok := NodeActions[action]; !ok {
		return invalid("unknown node action %q", action)
	}
	return s.mutate(ctx, change{actor: actor, action: "node.action", entity: "node", entityID: func() int64 { return nodeID },
		diff: map[string]string{"action": action, "result": result}}, func(store.DBTX) error { return nil })
}

// LogPanelAction records an admin action on the panel itself (update, cert renewal) in the audit log.
func (s *Service) LogPanelAction(ctx context.Context, actor Actor, action, result string) error {
	return s.mutate(ctx, change{actor: actor, action: "panel." + action, entity: "panel",
		diff: map[string]string{"result": result}}, func(store.DBTX) error { return nil })
}

// NodeByCode loads a node by code.
func (s *Service) NodeByCode(ctx context.Context, code string) (*store.Node, error) {
	return store.GetNodeByCode(ctx, s.st.DB, strings.ToUpper(code))
}

// Addresses lists a node's addresses.
func (s *Service) Addresses(ctx context.Context, nodeID int64) ([]*store.Address, error) {
	return store.ListAddresses(ctx, s.st.DB, nodeID)
}

// EnsureLocalNode returns the node that runs inside the panel process, creating it on first use.
func (s *Service) EnsureLocalNode(ctx context.Context, in NodeInput) (*store.Node, error) {
	nodes, err := store.ListNodes(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		if n.Local {
			return n, nil
		}
	}
	in.Local = true
	if in.Name == "" {
		in.Name = "Сервер панели"
	}
	n, _, err := s.CreateNode(ctx, ActorSystem, in)
	return n, err
}
