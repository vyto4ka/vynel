package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vyto4ka/vynel/internal/node/firewall"
)

// firewallCmd switches the managed nftables firewall (docs/INSTALL_GUIDE.md §7). The running
// panel or node picks the change up within 15 seconds.
func firewallCmd() *cobra.Command {
	c := &cobra.Command{Use: "firewall", Short: "Firewall: only SSH and what vynel serves is open, port scanners are banned"}

	var noTrap, noPing, noDDoS bool
	var allow []string
	on := &cobra.Command{
		Use: "on", Short: "Turn the firewall on",
		RunE: func(cmd *cobra.Command, _ []string) error {
			conf, err := firewall.LoadConf()
			if err != nil {
				return err
			}
			for _, a := range allow {
				if _, err := firewall.ParsePort(a); err != nil {
					return err
				}
				if !slices.Contains(conf.Allow, a) {
					conf.Allow = append(conf.Allow, a)
				}
			}
			conf.Enabled, conf.NoTrap, conf.NoPing, conf.NoDDoS = true, noTrap, noPing, noDDoS
			if err := firewall.SaveConf(conf); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "firewall on: rules load within 15 s (vynel or vynel-node must be running); check: vynel firewall status")
			return nil
		},
	}
	on.Flags().BoolVar(&noTrap, "no-trap", false, "do not ban addresses that scan closed ports")
	on.Flags().BoolVar(&noPing, "no-ping", false, "do not answer ping")
	on.Flags().BoolVar(&noDDoS, "no-ddos", false, "do not rate-limit open TCP/UDP ports")
	on.Flags().StringSliceVar(&allow, "allow", nil, "extra ports to open, e.g. 8080,5000/udp")

	off := &cobra.Command{
		Use: "off", Short: "Turn the firewall off and remove its rules now",
		RunE: func(cmd *cobra.Command, _ []string) error {
			conf, _ := firewall.LoadConf()
			conf.Enabled = false
			if err := firewall.SaveConf(conf); err != nil {
				return err
			}
			if err := firewall.Remove(cmd.Context()); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "firewall off: rules removed")
			return nil
		},
	}

	editAllow := func(add bool) func(cmd *cobra.Command, args []string) error {
		return func(cmd *cobra.Command, args []string) error {
			conf, err := firewall.LoadConf()
			if err != nil {
				return err
			}
			for _, a := range args {
				if _, err := firewall.ParsePort(a); err != nil {
					return err
				}
				conf.Allow = slices.DeleteFunc(conf.Allow, func(x string) bool { return x == a })
				if add {
					conf.Allow = append(conf.Allow, a)
				}
			}
			if err := firewall.SaveConf(conf); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "extra ports: %s\n", strings.Join(conf.Allow, " "))
			if add && (slices.Contains(args, "9443") || slices.Contains(args, "9443/tcp")) {
				fmt.Fprintln(cmd.OutOrStdout(), "note: port 9443 (node gateway) is opened automatically while an install token is pending; manual allow keeps it open to everyone permanently (prefer: vynel firewall gateway open|nodes)")
			}
			if !conf.Enabled {
				fmt.Fprintln(cmd.OutOrStdout(), "note: firewall is currently off (enable with: vynel firewall on)")
			}
			return nil
		}
	}
	allowCmd := &cobra.Command{Use: "allow PORT[/udp]...", Short: "Open extra ports (for your own services)", Args: cobra.MinimumNArgs(1), RunE: editAllow(true)}
	deny := &cobra.Command{Use: "deny PORT[/udp]...", Short: "Close ports opened with allow", Args: cobra.MinimumNArgs(1), RunE: editAllow(false)}

	editTrusted := func(add bool) func(cmd *cobra.Command, args []string) error {
		return func(cmd *cobra.Command, args []string) error {
			conf, err := firewall.LoadConf()
			if err != nil {
				return err
			}
			for _, raw := range args {
				norm, err := firewall.ParseTrusted(raw)
				if err != nil {
					return err
				}
				conf.Trusted = slices.DeleteFunc(conf.Trusted, func(x string) bool {
					if x == norm || x == raw {
						return true
					}
					xn, err := firewall.ParseTrusted(x)
					return err == nil && xn == norm
				})
				if add {
					conf.Trusted = append(conf.Trusted, norm)
				}
			}
			if err := firewall.SaveConf(conf); err != nil {
				return err
			}
			if len(conf.Trusted) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "trusted: none")
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "trusted: %s\n", strings.Join(conf.Trusted, " "))
			}
			if !conf.Enabled {
				fmt.Fprintln(cmd.OutOrStdout(), "note: firewall is currently off (enable with: vynel firewall on)")
			}
			return nil
		}
	}
	trustCmd := &cobra.Command{Use: "trust IP[/PREFIX]...", Short: "Always trust these IPs or CIDRs (never banned or rate-limited)", Args: cobra.MinimumNArgs(1), RunE: editTrusted(true)}
	untrustCmd := &cobra.Command{Use: "untrust IP[/PREFIX]...", Short: "Remove IPs or CIDRs from the permanent whitelist", Args: cobra.MinimumNArgs(1), RunE: editTrusted(false)}

	unblock := &cobra.Command{
		Use: "unblock IP|all", Short: "Lift the scanner ban from an address (or everyone)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := firewall.Unblock(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s unblocked\n", args[0])
			return nil
		},
	}

	status := &cobra.Command{
		Use: "status", Short: "Show what is open and who is banned",
		RunE: func(cmd *cobra.Command, _ []string) error { return firewallStatus(cmd.Context(), cmd) },
	}
	gateway := &cobra.Command{
		Use:   "gateway open|nodes",
		Short: "Node gateway port: open to everyone (a node's address changed) or only to the nodes (default)",
		Args:  cobra.ExactArgs(1), ValidArgs: []string{"open", "nodes"},
		RunE: func(cmd *cobra.Command, args []string) error {
			conf, err := firewall.LoadConf()
			if err != nil {
				return err
			}
			switch args[0] {
			case "open":
				conf.GatewayOpen = true
			case "nodes":
				conf.GatewayOpen = false
			default:
				return fmt.Errorf("expected open or nodes")
			}
			if err := firewall.SaveConf(conf); err != nil {
				return err
			}
			if conf.GatewayOpen {
				fmt.Fprintln(cmd.OutOrStdout(), "the node gateway port is open to everyone; once the nodes are back: vynel firewall gateway nodes")
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "the node gateway port is open only to the addresses the nodes connect from (and to everyone while an install token waits)")
			}
			if !conf.Enabled {
				fmt.Fprintln(cmd.OutOrStdout(), "note: firewall is currently off (enable with: vynel firewall on)")
			}
			return nil
		},
	}
	c.AddCommand(status, on, off, allowCmd, deny, trustCmd, untrustCmd, unblock, gateway)
	return c
}

func firewallStatus(ctx context.Context, cmd *cobra.Command) error {
	w := cmd.OutOrStdout()
	conf, err := firewall.LoadConf()
	if err != nil {
		return err
	}
	loaded := firewall.Present(ctx)
	state := "off"
	switch {
	case conf.Enabled && loaded:
		state = "on"
	case conf.Enabled:
		state = "on, but the rules are not loaded yet (is vynel / vynel-node running? journalctl -u vynel -u vynel-node | grep firewall)"
	case loaded:
		state = "off, the rules are being removed"
	}
	fmt.Fprintf(w, "firewall   %s\n", state)
	if !loaded {
		if _, err := exec.LookPath("nft"); err != nil {
			fmt.Fprintln(w, "nft        not installed (apt install nftables)")
		}
		return nil
	}
	script, _ := os.ReadFile(firewall.AppliedPath())
	writeFirewallScriptStatus(w, conf, string(script))
	if len(conf.Allow) > 0 {
		fmt.Fprintf(w, "by hand    %s\n", strings.Join(conf.Allow, " "))
	}
	if len(conf.Trusted) > 0 {
		fmt.Fprintf(w, "trusted    %s\n", strings.Join(conf.Trusted, " "))
	}
	fmt.Fprintf(w, "ping       %s\n", map[bool]string{true: "not answered", false: "answered (rate-limited)"}[conf.NoPing])
	fmt.Fprintf(w, "ddos       %s\n", map[bool]string{true: "off (--no-ddos)", false: "on (SYN/UDP/connection limits, stealth-scan filter)"}[conf.NoDDoS])
	if conf.NoTrap {
		fmt.Fprintln(w, "scanners   not banned (--no-trap)")
		return nil
	}
	banned := firewall.Banned(ctx)
	for i, e := range banned {
		if i == 20 {
			break
		}
		fmt.Fprintf(w, "banned     %s\n", e)
	}
	n := len(banned)
	fmt.Fprintf(w, "scanners   %d banned for 30m; lift: vynel firewall unblock IP|all\n", n)
	return nil
}

func writeFirewallScriptStatus(w io.Writer, conf firewall.Conf, script string) {
	ssh := firewall.SSHPortsString(script)
	fmt.Fprintf(w, "ssh        %s (new connections limited per address)\n", ssh)
	seenOpen := map[string]bool{}
	var limitedOrder []string
	limitedIPs := map[string][]string{}
	for _, l := range strings.Split(script, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasSuffix(l, " accept") || strings.Contains(l, "meter") || strings.Contains(l, "update") || strings.Contains(l, "add @") {
			continue
		}
		if strings.HasPrefix(l, "tcp dport") || strings.HasPrefix(l, "udp dport") {
			proto, rest, _ := strings.Cut(l, " dport ")
			if rest = strings.TrimSuffix(rest, " accept"); proto == "tcp" && rest == ssh {
				continue
			}
			key := proto + " " + rest
			if seenOpen[key] {
				continue
			}
			seenOpen[key] = true
			fmt.Fprintf(w, "open %s   %s\n", proto, rest)
			continue
		}
		if portKey, ips, ok := parseLimitedPortRule(l); ok {
			if _, exists := limitedIPs[portKey]; !exists {
				limitedOrder = append(limitedOrder, portKey)
			}
			limitedIPs[portKey] = append(limitedIPs[portKey], ips...)
		}
	}
	for _, portKey := range limitedOrder {
		fmt.Fprintf(w, "nodes only %s (from %s)\n", portKey, strings.Join(limitedIPs[portKey], ", "))
	}
	if conf.GatewayOpen {
		fmt.Fprintln(w, "gateway    open to everyone (restrict: vynel firewall gateway nodes)")
	}
}

func parseLimitedPortRule(line string) (portKey string, ips []string, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(line, "ip saddr { "):
		rest = strings.TrimPrefix(line, "ip saddr { ")
	case strings.HasPrefix(line, "ip6 saddr { "):
		rest = strings.TrimPrefix(line, "ip6 saddr { ")
	default:
		return "", nil, false
	}
	addrList, tail, found := strings.Cut(rest, " } ")
	if !found || !strings.HasSuffix(tail, " accept") {
		return "", nil, false
	}
	tail = strings.TrimSuffix(tail, " accept")
	proto, port, found := strings.Cut(tail, " dport ")
	if !found || (proto != "tcp" && proto != "udp") || strings.TrimSpace(port) == "" {
		return "", nil, false
	}
	for _, raw := range strings.Split(addrList, ",") {
		if a := strings.TrimSpace(raw); a != "" {
			ips = append(ips, a)
		}
	}
	if len(ips) == 0 {
		return "", nil, false
	}
	return port + "/" + proto, ips, true
}
