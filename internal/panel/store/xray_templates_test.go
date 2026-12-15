package store

import "testing"

func TestNodeConfigInboundClientJSON(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	n := &Node{Name: "Node", Code: "NL"}
	if err := CreateNode(ctx, st.DB, n); err != nil {
		t.Fatal(err)
	}
	nc := &NodeXrayConfig{NodeID: n.ID, ConfigJSON: "{}", ClientJSON: "default"}
	if err := SaveNodeConfig(ctx, st.DB, nc); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := st.DB.QueryRowContext(ctx, `SELECT inbound_clients_json FROM node_configs WHERE node_id=?`, n.ID).Scan(&raw); err != nil || raw != "{}" {
		t.Fatalf("empty inbound clients JSON = %q, err = %v", raw, err)
	}
	for _, legacy := range []string{"", "null"} {
		if _, err := st.DB.ExecContext(ctx, `UPDATE node_configs SET inbound_clients_json=? WHERE node_id=?`, legacy, n.ID); err != nil {
			t.Fatal(err)
		}
		loaded, err := GetNodeConfig(ctx, st.DB, n.ID)
		if err != nil || loaded.ClientForInbound("public") != nc.ClientJSON {
			t.Fatalf("legacy inbound clients %q: loaded %v, err %v", legacy, loaded, err)
		}
	}
	nc.InboundClients = map[string]string{"public": ""}
	if err := SaveNodeConfig(ctx, st.DB, nc); err != nil {
		t.Fatal(err)
	}
	loaded, err := GetNodeConfig(ctx, st.DB, n.ID)
	if err != nil || loaded.ClientForInbound("public") != "" || loaded.ClientForInbound("other") != nc.ClientJSON {
		t.Fatalf("explicit empty inbound override: loaded %v, err %v", loaded, err)
	}
}
