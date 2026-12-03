package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// agentCall runs one agentic operation over the control socket and decodes
// the result into out (when non-nil).
func agentCall(op string, payload map[string]any, out any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["op"] = op
	payload["actor"] = agentActor()
	resp, err := controlDial(socketPath, "agent", payload)
	if err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "request failed"
		}
		return fmt.Errorf("agent: %s", resp.Error)
	}
	if out == nil || len(resp.Data) == 0 {
		return nil
	}
	return json.Unmarshal(resp.Data, out)
}

func agentActor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return fmt.Sprintf("uid-%d", os.Getuid())
}

type agentInteraction struct {
	ID          string     `json:"id"`
	Agent       string     `json:"agent"`
	Prompt      string     `json:"prompt"`
	State       string     `json:"state"`
	ExitCode    *int       `json:"exit_code"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	OutputBytes int64      `json:"output_bytes"`
	Actor       string     `json:"actor"`
	Error       string     `json:"error"`
}

type agentSession struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	VMUID           string   `json:"vm_uid"`
	Agents          []string `json:"agents"`
	State           string   `json:"state"`
	Phase           string   `json:"phase"`
	Error           string   `json:"error"`
	SSHUser         string   `json:"ssh_user"`
	GuestIP         string   `json:"guest_ip"`
	HostKey         string   `json:"host_key"`
	SecretTransport string   `json:"secret_transport"`
	InjectedVia     string   `json:"injected_via"`
	Secrets         []struct {
		Name string `json:"name"`
		Env  string `json:"env"`
	} `json:"secrets"`
	Egress struct {
		Mode         string   `json:"mode"`
		Domains      []string `json:"domains"`
		AllowPrivate bool     `json:"allow_private"`
	} `json:"egress"`
	Repository   string             `json:"repository"`
	Workdir      string             `json:"workdir"`
	CreatedAt    time.Time          `json:"created_at"`
	Interactions []agentInteraction `json:"interactions"`
	Phases       []struct {
		Name   string `json:"name"`
		Label  string `json:"label"`
		State  string `json:"state"`
		Detail string `json:"detail"`
	} `json:"phases"`
}

type agentCatalogEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Credentials []struct {
		Env string `json:"env"`
	} `json:"credentials"`
	RuntimeDomains []string `json:"runtime_domains"`
}

type agentCatalog struct {
	Catalog []agentCatalogEntry `json:"catalog"`
	Presets map[string][]string `json:"presets"`
}

func printJSON(w io.Writer, v any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(v)
}

func newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Provision and drive AI agent VMs (Copilot, Claude Code, Codex, Gemini, OpenClaw)",
		Long: "Agentic sessions run AI coding agents inside a dedicated VM. API keys are kept in the " +
			"daemon's encrypted vault and injected into guest tmpfs (vsock via kube-vm-init, or SSH) " +
			"before agents start. Prompts, key injections, shells and egress denials are recorded in a " +
			"timestamped, hash-chained audit log, and outbound traffic can be limited to a domain allowlist.",
		Example: strings.TrimSpace(`
  kubevmctl agent secret set copilot-token --env COPILOT_GITHUB_TOKEN < token.txt
  kubevmctl agent create dev --agent copilot --base-disk ubuntu-agentic --secret copilot-token --preset GitHub
  kubevmctl agent prompt dev --agent copilot "Summarise the open TODOs in this repository"
  kubevmctl agent audit dev --verify
`),
	}
	cmd.AddCommand(newAgentCatalogCmd(), newAgentSecretCmd(), newAgentCreateCmd(), newAgentListCmd(),
		newAgentShowCmd(), newAgentLogsCmd(), newAgentModelsCmd(), newAgentPromptCmd(), newAgentOutputCmd(), newAgentCancelCmd(),
		newAgentAuditCmd(), newAgentEgressCmd(), newAgentInjectCmd(), newAgentDeleteCmd())
	return cmd
}

func newAgentCatalogCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "catalog", Short: "List supported agents, their credentials and egress presets", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out agentCatalog
			if err := agentCall("catalog", nil, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "AGENT\tNAME\tCREDENTIALS\tRUNTIME DOMAINS")
			for _, a := range out.Catalog {
				// Any one credential is sufficient.
				var creds []string
				for _, c := range a.Credentials {
					creds = append(creds, c.Env)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.ID, a.Name, strings.Join(creds, " | "), strings.Join(a.RuntimeDomains, ","))
			}
			names := make([]string, 0, len(out.Presets))
			for name := range out.Presets {
				names = append(names, name)
			}
			sort.Strings(names)
			fmt.Fprintln(tw, "\nPRESET\tDOMAINS")
			for _, name := range names {
				fmt.Fprintf(tw, "%s\t%s\n", name, strings.Join(out.Presets[name], ","))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newAgentSecretCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "secret", Short: "Manage API keys in the daemon vault (values are never printed)"}
	var env, description, fromFile string
	set := &cobra.Command{
		Use:   "set NAME --env ENV_VAR [--from-file PATH]",
		Short: "Create or rotate a vault key; the value is read from --from-file, stdin, or a hidden prompt",
		Long: "Create or rotate a vault key. The value is never accepted as an argument so it does not " +
			"appear in shell history or process listings. One trailing newline is removed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			value, err := readSecretValue(cmd, args[0], fromFile)
			if err != nil {
				return err
			}
			payload := map[string]any{"name": args[0], "env": env, "description": description, "value": string(value)}
			clear(value)
			var out struct {
				Secret struct {
					Name        string `json:"name"`
					Env         string `json:"env"`
					Fingerprint string `json:"fingerprint"`
					Length      int    `json:"length"`
				} `json:"secret"`
			}
			err = agentCall("secret.put", payload, &out)
			delete(payload, "value")
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stored %s (%s) fingerprint=%s length=%d\n", out.Secret.Name, out.Secret.Env, out.Secret.Fingerprint, out.Secret.Length)
			return nil
		},
	}
	set.Flags().StringVar(&env, "env", "", "environment variable the agents read (for example COPILOT_GITHUB_TOKEN)")
	set.Flags().StringVar(&description, "description", "", "optional description")
	set.Flags().StringVar(&fromFile, "from-file", "", "read the value from a file instead of stdin")
	_ = set.MarkFlagRequired("env")

	var asJSON bool
	list := &cobra.Command{
		Use: "list", Short: "List vault keys (metadata and fingerprints only)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out struct {
				Secrets []struct {
					Name        string    `json:"name"`
					Env         string    `json:"env"`
					Description string    `json:"description"`
					Fingerprint string    `json:"fingerprint"`
					Length      int       `json:"length"`
					UpdatedAt   time.Time `json:"updated_at"`
				} `json:"secrets"`
			}
			if err := agentCall("secret.list", nil, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out.Secrets)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tENV\tFINGERPRINT\tLENGTH\tUPDATED\tDESCRIPTION")
			for _, s := range out.Secrets {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", s.Name, s.Env, s.Fingerprint, s.Length, s.UpdatedAt.Local().Format(time.RFC3339), s.Description)
			}
			return tw.Flush()
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	del := &cobra.Command{
		Use: "delete NAME", Short: "Delete a vault key", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := agentCall("secret.delete", map[string]any{"name": args[0]}, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted %s\n", args[0])
			return nil
		},
	}
	cmd.AddCommand(set, list, del)
	return cmd
}

func readSecretValue(cmd *cobra.Command, name, fromFile string) ([]byte, error) {
	var value []byte
	var err error
	switch {
	case fromFile != "":
		value, err = os.ReadFile(fromFile)
	case isTerminal(cmd.InOrStdin()):
		fmt.Fprintf(cmd.ErrOrStderr(), "Value for %s: ", name)
		value, err = term.ReadPassword(int(cmd.InOrStdin().(*os.File).Fd()))
		fmt.Fprintln(cmd.ErrOrStderr())
	default:
		value, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10+1))
	}
	if err != nil {
		return nil, fmt.Errorf("read secret value: %w", err)
	}
	value = bytes.TrimSuffix(value, []byte("\n"))
	value = bytes.TrimSuffix(value, []byte("\r"))
	if len(value) == 0 {
		return nil, errors.New("secret value is empty")
	}
	return value, nil
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func newAgentCreateCmd() *cobra.Command {
	var (
		agents, secrets, allow, presets []string
		transport, egressMode, install  string
		sshUser, repository, workdir    string
		hostKey, baseDiskName, template string
		payloadFile                     string
		guestConfigPath                 string
		mem, cpu                        int
		protectMemory, allowPrivate     bool
		noAgentDomains, wait            bool
	)
	cmd := &cobra.Command{
		Use:   "create NAME --agent ID --base-disk IMAGE",
		Short: "Provision a VM with agents installed, keys injected and egress filtered",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var catalog agentCatalog
			if err := agentCall("catalog", nil, &catalog); err != nil {
				return err
			}
			payload := map[string]any{}
			if template != "" {
				resp, err := controlDial(socketPath, "configs-list", nil)
				if err != nil {
					return fmt.Errorf("list templates: %w", err)
				}
				if !resp.OK {
					return fmt.Errorf("list templates: %s", resp.Error)
				}
				found := false
				for _, cfg := range resp.Configs {
					if cfg["id"] == template || cfg["name"] == template {
						if p, ok := cfg["payload"].(map[string]any); ok {
							payload = p
						}
						found = true
						break
					}
				}
				if !found {
					return fmt.Errorf("template %q not found", template)
				}
			}
			if payloadFile != "" {
				raw, err := os.ReadFile(payloadFile)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					return fmt.Errorf("parse %s: %w", payloadFile, err)
				}
			}
			if baseDiskName != "" {
				payload["base_disk"] = baseDiskName
			}
			if cmd.Flags().Changed("mem") || payload["mem"] == nil {
				payload["mem"] = mem
			}
			if cmd.Flags().Changed("cpu") || payload["cpu"] == nil {
				payload["cpu"] = cpu
			}
			if err := setGuestConfigPayload(payload, guestConfigPath); err != nil {
				return err
			}
			domains, err := resolveDomains(catalog, agents, allow, presets, !noAgentDomains)
			if err != nil {
				return err
			}
			var bindings []map[string]any
			for _, spec := range secrets {
				name, env, _ := strings.Cut(spec, "=")
				bindings = append(bindings, map[string]any{"name": name, "env": env})
			}
			req := map[string]any{
				"name": args[0], "agents": agents, "payload": payload, "ssh_user": sshUser, "secrets": bindings,
				"secret_transport": transport, "protect_memory": protectMemory, "install": install,
				"egress":   map[string]any{"mode": egressMode, "domains": domains, "allow_private": allowPrivate},
				"host_key": hostKey, "repository": repository, "workdir": workdir,
			}
			var out struct {
				Session agentSession `json:"session"`
			}
			if err := agentCall("session.create", req, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "session %s (%s) provisioning VM %s\n", out.Session.Name, out.Session.ID, out.Session.VMUID)
			if !wait {
				fmt.Fprintf(cmd.OutOrStdout(), "follow progress with: kubevmctl agent logs %s --follow\n", out.Session.Name)
				return nil
			}
			if err := followProvisionLog(cmd.OutOrStdout(), out.Session.ID); err != nil {
				return err
			}
			var final struct {
				Session agentSession `json:"session"`
			}
			if err := agentCall("session.get", map[string]any{"id": out.Session.ID}, &final); err != nil {
				return err
			}
			if final.Session.State != "ready" {
				return fmt.Errorf("session %s is %s: %s", final.Session.Name, final.Session.State, final.Session.Error)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "session %s is ready (keys via %s)\n", final.Session.Name, final.Session.InjectedVia)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringSliceVarP(&agents, "agent", "a", nil, "agent to install and start (repeatable): copilot, claude, codex, gemini, openclaw")
	f.StringArrayVar(&secrets, "secret", nil, "vault key to inject, as NAME or NAME=ENV_VAR (repeatable)")
	f.StringVar(&transport, "transport", "auto", "key transport: auto (vsock, falling back to SSH), vsock (kube-vm-init memory files) or ssh (guest tmpfs)")
	f.BoolVar(&protectMemory, "protect-memory", false, "lock and protect guest memory (always on for vsock and auto)")
	f.StringVar(&egressMode, "egress-mode", "allowlist", "egress policy: allowlist or open")
	f.StringSliceVar(&allow, "allow", nil, "allowed domain; example.com includes subdomains, *.example.com only subdomains (repeatable)")
	f.StringSliceVar(&presets, "preset", nil, "add a domain preset, for example GitHub, npm, PyPI (repeatable)")
	f.BoolVar(&noAgentDomains, "no-agent-domains", false, "do not allow the selected agents' model API domains automatically")
	f.BoolVar(&allowPrivate, "allow-private", false, "allow connections to private (RFC1918/ULA) addresses")
	f.StringVar(&install, "install", "missing", "agent installation: missing, always or never (use never with a prebuilt agentic image)")
	f.StringVar(&sshUser, "ssh-user", "ubuntu", "existing guest user that runs the agents")
	f.StringVar(&repository, "repo", "", "https:// repository to clone into the workdir")
	f.StringVar(&workdir, "workdir", "", "agent working directory relative to the user's home")
	f.StringVar(&hostKey, "host-key", "", "expected SSH host key fingerprint (SHA256:...); default trusts on first use")
	f.StringVar(&baseDiskName, "base-disk", "", "library base disk image to boot")
	f.StringVar(&template, "template", "", "start from a saved configuration template (ID or name)")
	f.StringVar(&payloadFile, "payload-file", "", "JSON VM start payload to extend")
	f.StringVar(&guestConfigPath, "guest-config", "", guestConfigFlagUsage+"; agent VMs keep DHCP on their NAT interface")
	f.IntVar(&mem, "mem", 4096, "memory in MiB")
	f.IntVar(&cpu, "cpu", 2, "vCPUs")
	f.BoolVar(&wait, "wait", false, "stream the provisioning log and wait until the session is ready")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func resolveDomains(catalog agentCatalog, agents, allow, presets []string, withAgents bool) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(list ...string) {
		for _, d := range list {
			d = strings.ToLower(strings.TrimSpace(d))
			if d != "" && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	add(allow...)
	for _, preset := range presets {
		matched := false
		for name, domains := range catalog.Presets {
			if strings.EqualFold(name, preset) {
				add(domains...)
				matched = true
			}
		}
		if !matched {
			return nil, fmt.Errorf("unknown preset %q (see kubevmctl agent catalog)", preset)
		}
	}
	if withAgents {
		for _, id := range agents {
			for _, a := range catalog.Catalog {
				if a.ID == id {
					add(a.RuntimeDomains...)
				}
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func followProvisionLog(w io.Writer, session string) error {
	offset := int64(0)
	for {
		var chunk struct {
			Data   string `json:"data"`
			Offset int64  `json:"offset"`
			Done   bool   `json:"done"`
		}
		if err := agentCall("session.log", map[string]any{"id": session, "offset": offset}, &chunk); err != nil {
			return err
		}
		io.WriteString(w, chunk.Data)
		offset = chunk.Offset
		if chunk.Done && chunk.Data == "" {
			return nil
		}
		if chunk.Data == "" {
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func newAgentListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "list", Short: "List agent sessions", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out struct {
				Sessions []agentSession `json:"sessions"`
			}
			if err := agentCall("session.list", nil, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out.Sessions)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tID\tSTATE\tAGENTS\tVM\tIP\tKEYS\tEGRESS\tPROMPTS")
			for _, s := range out.Sessions {
				egressLabel := s.Egress.Mode
				if s.Egress.Mode == "allowlist" {
					egressLabel = fmt.Sprintf("allowlist(%d)", len(s.Egress.Domains))
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d via %s\t%s\t%d\n", s.Name, s.ID, s.State, strings.Join(s.Agents, ","),
					s.VMUID, s.GuestIP, len(s.Secrets), firstNonEmpty(s.InjectedVia, s.SecretTransport), egressLabel, len(s.Interactions))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func newAgentShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show SESSION", Short: "Show an agent session as JSON", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct {
				Session json.RawMessage `json:"session"`
			}
			if err := agentCall("session.get", map[string]any{"id": args[0]}, &out); err != nil {
				return err
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, out.Session, "", "  "); err != nil {
				return err
			}
			pretty.WriteByte('\n')
			_, err := pretty.WriteTo(cmd.OutOrStdout())
			return err
		},
	}
}

func newAgentLogsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use: "logs SESSION", Short: "Print the provisioning log", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if follow {
				return followProvisionLog(cmd.OutOrStdout(), args[0])
			}
			offset := int64(0)
			for {
				var chunk struct {
					Data   string `json:"data"`
					Offset int64  `json:"offset"`
				}
				if err := agentCall("session.log", map[string]any{"id": args[0], "offset": offset}, &chunk); err != nil {
					return err
				}
				if chunk.Data == "" {
					return nil
				}
				io.WriteString(cmd.OutOrStdout(), chunk.Data)
				offset = chunk.Offset
			}
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming until provisioning finishes")
	return cmd
}

func newAgentPromptCmd() *cobra.Command {
	var (
		agent, model, file string
		cont, detachPrompt bool
		timeout            time.Duration
	)
	cmd := &cobra.Command{
		Use:   "prompt SESSION [PROMPT...]",
		Short: "Send a prompt to an agent and stream its output (Ctrl-C cancels the prompt)",
		Long: "Send a prompt to an agent in a ready session. The prompt comes from the arguments, --file, or stdin. " +
			"Output streams until the agent finishes; the command exits non-zero if the prompt fails. " +
			"Press Ctrl-C once to cancel the prompt in the VM, twice to stop following.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			prompt := strings.Join(args[1:], " ")
			switch {
			case file == "-":
				raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10+1))
				if err != nil {
					return err
				}
				prompt = string(raw)
			case file != "":
				raw, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				prompt = string(raw)
			case prompt == "" && !isTerminal(cmd.InOrStdin()):
				raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10+1))
				if err != nil {
					return err
				}
				prompt = string(raw)
			}
			if strings.TrimSpace(prompt) == "" {
				return errors.New("prompt is empty")
			}
			if agent == "" {
				var err error
				if agent, err = sessionAgent(args[0]); err != nil {
					return err
				}
			}
			if model != "" {
				warnUnlistedModel(cmd.ErrOrStderr(), args[0], agent, model)
			}
			var submitted struct {
				Interaction agentInteraction `json:"interaction"`
				Session     string           `json:"session"`
			}
			req := map[string]any{"session": args[0], "agent": agent, "prompt": prompt, "continue": cont, "model": model,
				"timeout_sec": int(timeout / time.Second)}
			if err := agentCall("prompt.submit", req, &submitted); err != nil {
				return err
			}
			if detachPrompt {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\n", submitted.Interaction.ID)
				return nil
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "prompt %s queued for %s\n", submitted.Interaction.ID, agent)
			return followPrompt(cmd, submitted.Session, submitted.Interaction.ID, true)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&agent, "agent", "a", "", "agent to prompt (default: the session's only agent)")
	f.StringVar(&model, "model", "", "model override, when the agent supports it (see kubevmctl agent models)")
	f.BoolVarP(&cont, "continue", "c", false, "continue the agent's previous conversation")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "maximum prompt run time")
	f.StringVarP(&file, "file", "f", "", "read the prompt from a file (- for stdin)")
	f.BoolVarP(&detachPrompt, "detach", "d", false, "print the prompt ID and return without streaming")
	return cmd
}

// sessionAgent returns the only agent installed in a session.
func sessionAgent(ref string) (string, error) {
	var out struct {
		Session agentSession `json:"session"`
	}
	if err := agentCall("session.get", map[string]any{"id": ref}, &out); err != nil {
		return "", err
	}
	if len(out.Session.Agents) != 1 {
		return "", fmt.Errorf("session has agents %s; choose one with --agent", strings.Join(out.Session.Agents, ", "))
	}
	return out.Session.Agents[0], nil
}

type agentModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Sources     []string `json:"sources"`
}

type agentModelSource struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Count  int    `json:"count"`
	Detail string `json:"detail"`
}

type agentModelList struct {
	Agent     string             `json:"agent"`
	Models    []agentModel       `json:"models"`
	Sources   []agentModelSource `json:"sources"`
	FetchedAt time.Time          `json:"fetched_at"`
	Cached    bool               `json:"cached"`
}

func printModelSources(w io.Writer, sources []agentModelSource) {
	for _, s := range sources {
		status := fmt.Sprintf("%d models", s.Count)
		if !s.OK {
			status = "unavailable"
		}
		if s.Detail != "" {
			status += ": " + s.Detail
		}
		fmt.Fprintf(w, "%s %s: %s\n", s.Kind, s.Name, status)
	}
}

func newAgentModelsCmd() *cobra.Command {
	var (
		agent           string
		refresh, asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "models SESSION",
		Short: "List the models an agent can be prompted with",
		Long: "List the models for --model. The list merges the models the installed agent CLI reports " +
			"with those the provider API offers to the session's injected key, when the egress policy " +
			"allows the provider's API host. Lists are cached for ten minutes; --refresh fetches them again.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if agent == "" {
				var err error
				if agent, err = sessionAgent(args[0]); err != nil {
					return err
				}
			}
			var list agentModelList
			if err := agentCall("models.list", map[string]any{"session": args[0], "agent": agent, "refresh": refresh}, &list); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), list)
			}
			printModelSources(cmd.ErrOrStderr(), list.Sources)
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "MODEL\tNAME\tSOURCES")
			for _, m := range list.Models {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", m.ID, m.Name, strings.Join(m.Sources, ","))
			}
			return tw.Flush()
		},
	}
	f := cmd.Flags()
	f.StringVarP(&agent, "agent", "a", "", "agent whose models to list (default: the session's only agent)")
	f.BoolVar(&refresh, "refresh", false, "fetch the lists again instead of using the cache")
	f.BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// warnUnlistedModel warns when model is missing from the agent's model list.
// Lists may be incomplete, so the prompt is still sent.
func warnUnlistedModel(w io.Writer, session, agent, model string) {
	var list agentModelList
	if agentCall("models.list", map[string]any{"session": session, "agent": agent}, &list) != nil {
		return
	}
	listed := false
	for _, s := range list.Sources {
		listed = listed || s.OK && s.Count > 0
	}
	if !listed {
		return
	}
	for _, m := range list.Models {
		if m.ID == model {
			return
		}
	}
	fmt.Fprintf(w, "warning: model %q is not among the %d models listed for %s (kubevmctl agent models %s); sending anyway\n",
		model, len(list.Models), agent, session)
}

// followPrompt streams a prompt's output. With cancelOnInterrupt, the first
// Ctrl-C cancels the prompt in the VM and the second stops following.
func followPrompt(cmd *cobra.Command, session, id string, cancelOnInterrupt bool) error {
	interrupts := make(chan os.Signal, 2)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	cancelled := false
	offset := int64(0)
	for {
		select {
		case <-interrupts:
			if !cancelOnInterrupt || cancelled {
				return fmt.Errorf("stopped following prompt %s; it continues in the VM", id)
			}
			cancelled = true
			fmt.Fprintf(cmd.ErrOrStderr(), "\ncancelling prompt %s (Ctrl-C again to stop following)\n", id)
			if err := agentCall("prompt.cancel", map[string]any{"session": session, "id": id}, nil); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), err)
			}
		default:
		}
		var chunk struct {
			Data        string           `json:"data"`
			Offset      int64            `json:"offset"`
			Done        bool             `json:"done"`
			Interaction agentInteraction `json:"interaction"`
		}
		if err := agentCall("prompt.stream", map[string]any{"session": session, "id": id, "offset": offset}, &chunk); err != nil {
			return err
		}
		io.WriteString(cmd.OutOrStdout(), chunk.Data)
		offset = chunk.Offset
		if chunk.Done && chunk.Data == "" {
			it := chunk.Interaction
			if it.State == "succeeded" {
				return nil
			}
			detail := it.State
			if it.ExitCode != nil {
				detail += fmt.Sprintf(" (exit %d)", *it.ExitCode)
			}
			if it.Error != "" {
				detail += ": " + it.Error
			}
			return fmt.Errorf("prompt %s %s", id, detail)
		}
	}
}

func newAgentOutputCmd() *cobra.Command {
	return &cobra.Command{
		Use: "output SESSION PROMPT_ID", Short: "Print (and follow) the stored output of a prompt", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := resolveAgentSessionID(args[0])
			if err != nil {
				return err
			}
			return followPrompt(cmd, id, args[1], false)
		},
	}
}

func resolveAgentSessionID(ref string) (string, error) {
	var out struct {
		Session agentSession `json:"session"`
	}
	if err := agentCall("session.get", map[string]any{"id": ref}, &out); err != nil {
		return "", err
	}
	return out.Session.ID, nil
}

func newAgentCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use: "cancel SESSION PROMPT_ID", Short: "Cancel a queued or running prompt", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := agentCall("prompt.cancel", map[string]any{"session": args[0], "id": args[1]}, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "cancelled %s\n", args[1])
			return nil
		},
	}
}

type agentAuditEvent struct {
	Seq     uint64         `json:"seq"`
	Time    time.Time      `json:"time"`
	Session string         `json:"session"`
	Actor   string         `json:"actor"`
	Type    string         `json:"type"`
	Data    map[string]any `json:"data"`
	Hash    string         `json:"hash"`
}

func newAgentAuditCmd() *cobra.Command {
	var (
		limit          int
		verify, asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "audit [SESSION]",
		Short: "Print the timestamped audit trail, or verify its hash chain",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if verify {
				var result struct {
					Valid       bool   `json:"valid"`
					Events      uint64 `json:"events"`
					Head        string `json:"head"`
					FirstBadSeq uint64 `json:"first_bad_seq"`
					Error       string `json:"error"`
				}
				if err := agentCall("audit.verify", nil, &result); err != nil {
					return err
				}
				if !result.Valid {
					return fmt.Errorf("audit chain INVALID at seq %d: %s", result.FirstBadSeq, result.Error)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "audit chain valid: %d events, head %s\n", result.Events, result.Head)
				return nil
			}
			payload := map[string]any{"limit": limit}
			if len(args) == 1 {
				payload["session"] = args[0]
			}
			var out struct {
				Events []agentAuditEvent `json:"events"`
			}
			if err := agentCall("audit.list", payload, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out.Events)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SEQ\tTIME (UTC)\tSESSION\tACTOR\tEVENT\tDETAILS")
			for _, e := range out.Events {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", e.Seq, e.Time.UTC().Format("2006-01-02T15:04:05.000Z"), e.Session, e.Actor, e.Type, auditDetails(e.Data))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 200, "maximum events to print (newest)")
	cmd.Flags().BoolVar(&verify, "verify", false, "verify the SHA-256 hash chain of the whole log")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func auditDetails(data map[string]any) string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := fmt.Sprint(data[k])
		if raw, err := json.Marshal(data[k]); err == nil {
			if _, isString := data[k].(string); !isString {
				v = string(raw)
			}
		}
		v = strings.ReplaceAll(v, "\n", "⏎")
		if len(v) > 80 {
			v = v[:77] + "..."
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

func newAgentEgressCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "egress", Short: "Inspect or change a session's layer-7 egress policy"}
	var asJSON bool
	get := &cobra.Command{
		Use: "get SESSION", Short: "Show the egress policy, counters and recent decisions", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct {
				Active bool `json:"active"`
				Policy struct {
					Mode         string   `json:"mode"`
					Domains      []string `json:"domains"`
					AllowPrivate bool     `json:"allow_private"`
				} `json:"policy"`
				Decisions []struct {
					Time    time.Time `json:"time"`
					Kind    string    `json:"kind"`
					Host    string    `json:"host"`
					Allowed bool      `json:"allowed"`
					Reason  string    `json:"reason"`
				} `json:"decisions"`
				Stats struct {
					Allowed uint64 `json:"allowed"`
					Denied  uint64 `json:"denied"`
				} `json:"stats"`
			}
			if err := agentCall("egress.get", map[string]any{"id": args[0]}, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), out)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "mode=%s active=%t allow_private=%t allowed=%d denied=%d\n", out.Policy.Mode, out.Active, out.Policy.AllowPrivate, out.Stats.Allowed, out.Stats.Denied)
			for _, d := range out.Policy.Domains {
				fmt.Fprintf(w, "  allow %s\n", d)
			}
			if len(out.Decisions) > 0 {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "\nTIME (UTC)\tKIND\tHOST\tDECISION\tREASON")
				for _, d := range out.Decisions {
					decision := "deny"
					if d.Allowed {
						decision = "allow"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.Time.UTC().Format(time.RFC3339), d.Kind, d.Host, decision, d.Reason)
				}
				return tw.Flush()
			}
			return nil
		},
	}
	get.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	var (
		mode                  string
		allow, remove, preset []string
		allowPrivate, replace bool
	)
	set := &cobra.Command{
		Use: "set SESSION", Short: "Update the egress policy of a running session (audited)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var current struct {
				Policy struct {
					Mode         string   `json:"mode"`
					Domains      []string `json:"domains"`
					AllowPrivate bool     `json:"allow_private"`
				} `json:"policy"`
			}
			if err := agentCall("egress.get", map[string]any{"id": args[0]}, &current); err != nil {
				return err
			}
			var catalog agentCatalog
			if len(preset) > 0 {
				if err := agentCall("catalog", nil, &catalog); err != nil {
					return err
				}
			}
			base := current.Policy.Domains
			if replace {
				base = nil
			}
			domains, err := resolveDomains(catalog, nil, append(append([]string(nil), base...), allow...), preset, false)
			if err != nil {
				return err
			}
			drop := map[string]bool{}
			for _, d := range remove {
				drop[strings.ToLower(strings.TrimSpace(d))] = true
			}
			kept := domains[:0]
			for _, d := range domains {
				if !drop[d] {
					kept = append(kept, d)
				}
			}
			policy := map[string]any{"mode": current.Policy.Mode, "domains": kept, "allow_private": current.Policy.AllowPrivate}
			if mode != "" {
				policy["mode"] = mode
			}
			if cmd.Flags().Changed("allow-private") {
				policy["allow_private"] = allowPrivate
			}
			var out struct {
				Policy struct {
					Mode    string   `json:"mode"`
					Domains []string `json:"domains"`
				} `json:"policy"`
			}
			if err := agentCall("egress.set", map[string]any{"id": args[0], "policy": policy}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "egress %s: %s\n", out.Policy.Mode, strings.Join(out.Policy.Domains, ", "))
			return nil
		},
	}
	set.Flags().StringVar(&mode, "mode", "", "allowlist or open")
	set.Flags().StringSliceVar(&allow, "allow", nil, "add an allowed domain (repeatable)")
	set.Flags().StringSliceVar(&remove, "remove", nil, "remove an allowed domain (repeatable)")
	set.Flags().StringSliceVar(&preset, "preset", nil, "add a domain preset (repeatable)")
	set.Flags().BoolVar(&replace, "replace", false, "replace the domain list instead of extending it")
	set.Flags().BoolVar(&allowPrivate, "allow-private", false, "allow private (RFC1918/ULA) destinations")
	cmd.AddCommand(get, set)
	return cmd
}

func newAgentInjectCmd() *cobra.Command {
	return &cobra.Command{
		Use: "inject SESSION", Short: "Re-inject the session's vault keys (for example after rotation) and restart agent services", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct {
				Session agentSession `json:"session"`
			}
			if err := agentCall("session.inject", map[string]any{"id": args[0]}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "injected %d keys into %s via %s\n", len(out.Session.Secrets), out.Session.Name, out.Session.InjectedVia)
			return nil
		},
	}
}

func newAgentDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use: "delete SESSION", Short: "Stop and delete the agent VM; the audit trail is kept", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := agentCall("session.delete", map[string]any{"id": args[0]}, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "deleted %s\n", args[0])
			return nil
		},
	}
}
