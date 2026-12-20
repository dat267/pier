package coding

// Port of core/slash-commands.ts: the built-in slash commands.

// BuiltinSlashCommand is one built-in command.
type BuiltinSlashCommand struct {
	Name         string
	Description  string
	ArgumentHint string
}

// BuiltinSlashCommands are the built-in slash commands.
var BuiltinSlashCommands = []BuiltinSlashCommand{
	{Name: "settings", Description: "Open settings menu"},
	{Name: "model", Description: "Select model (opens selector UI)", ArgumentHint: "<provider/model>"},
	{Name: "tree", Description: "Navigate session tree (switch branches)"},
	{Name: "thinking", Description: "Set thinking level", ArgumentHint: "<level>"},
	{Name: "scoped-models", Description: "Enable/disable models for Ctrl+P cycling"},
	{Name: "export", Description: "Export session (HTML default, or specify path: .html/.jsonl)"},
	{Name: "import", Description: "Import a JSONL session, preserving its ID and working directory"},
	{Name: "copy", Description: "Copy last agent message to clipboard"},
	{Name: "name", Description: "Set session display name"},
	{Name: "session", Description: "Show session info and stats"},
	{Name: "changelog", Description: "Show changelog entries"},
	{Name: "goal", Description: "Show current goal status or manage goal lifecycle", ArgumentHint: "set|status|pause|resume|clear"},
	// D496: the pier-only feature toggles, which stay out of /settings.
	{Name: "features", Description: "Turn " + AppName + "-only features on or off"},
	{Name: "tools", Description: "Enable or disable the agent's tools for this session"},
	// D537: a recurring or self-paced prompt, pier-only; D577 gives it the same
	// four words as /goal, and a bare /loop shows the loop.
	{Name: "loop", Description: "Repeat a prompt on an interval: start, pause, resume or status", ArgumentHint: "start|pause|resume|status"},
	// D870: pier-only like background tool calls (D538); lists what still runs.
	{Name: "tasks", Description: "Show running background tasks"},
	{Name: "hotkeys", Description: "Show all keyboard shortcuts"},
	{Name: "fork", Description: "Create a new fork from a previous user message"},
	{Name: "clone", Description: "Duplicate the current session at the current position"},
	{Name: "tail", Description: "Start a new session from the live context, dropping compacted history"},
	{Name: "trust", Description: "Save project trust decision for future sessions"},
	{Name: "login", Description: "Configure provider authentication", ArgumentHint: "<provider>"},
	{Name: "logout", Description: "Remove provider authentication"},
	{Name: "new", Description: "Start a new session"},
	{Name: "compact", Description: "Manually compact the session context"},
	{Name: "resume", Description: "Resume another session"},
	// D41: extensions are out of scope, so the reload notice names only the
	// resources this port reloads (upstream lists extensions too).
	{Name: "reload", Description: "Reload keybindings, skills, prompts, themes, and context files"},
	{Name: "quit", Description: "Quit " + AppName},
}
