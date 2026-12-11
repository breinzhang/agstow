package cli

import (
	"fmt"
	"sort"
	"strings"
)

// completionShells lists the shells accepted by `agstow completion`.
var completionShells = []string{"bash", "zsh", "fish", "powershell"}

// completionL1Commands are the first-level commands offered by the shell
// completion scripts. It must stay duplicate-free: the generated scripts
// offer this list verbatim (plus nothing else), so any duplicate here would
// surface twice in real shell completion.
var completionL1Commands = []string{
	"init", "apply", "import", "unimport", "sync", "link", "add", "unlink",
	"remove", "rm", "clean", "status", "list", "ls", "catalog", "browse",
	"projects", "doctor", "remote", "group", "update", "completion",
	"version", "help",
}

// completionKinds are the asset kinds offered after link/unlink/catalog.
// The dynamic `agstow __complete kinds` helper already includes these, so
// scripts must offer either the static list or the dynamic output — never
// both, or the built-in kinds would be suggested twice.
var completionKinds = []string{"skills", "agents", "commands", "all"}

func cmdCompletion(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: %s completion <%s>", appName, strings.Join(completionShells, "|"))
	}
	shell := strings.ToLower(strings.TrimSpace(args[0]))
	switch shell {
	case "bash":
		fmt.Print(bashCompletionScript())
	case "zsh":
		fmt.Print(zshCompletionScript())
	case "fish":
		fmt.Print(fishCompletionScript())
	case "powershell", "pwsh":
		fmt.Print(powershellCompletionScript())
	default:
		return fmt.Errorf("unsupported shell %q; supported shells: %s", args[0], strings.Join(completionShells, ", "))
	}
	return nil
}

// --- read-only dynamic completion helpers ---------------------------------
//
// These helpers power the dynamic word lists baked into the completion
// scripts (via the __agstow_* functions). They must never write to disk,
// never acquire locks and stay silent (empty output, exit 0) when agstow
// is not initialized, so shells never print stray errors while completing.

// completionCandidates prints the dynamic completion word list for a
// completion category (groups, repos or kinds). All errors are swallowed:
// completion must be fast, read-only and silent.
func completionCandidates(category string) {
	var words []string
	switch category {
	case "groups":
		words = completionGroupNames()
	case "repos":
		words = completionRepoAliases()
	case "kinds":
		words = completionKindNames()
	default:
		return
	}
	for _, w := range words {
		fmt.Println(w)
	}
}

// completionGroupNames reads skill-groups.json without creating anything.
func completionGroupNames() []string {
	store, _, err := readSkillGroupStoreIfExists()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(store.groups))
	for name := range store.groups {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// completionRepoAliases lists configured remote repository aliases from the
// global config. Missing or broken configs yield an empty list silently.
func completionRepoAliases() []string {
	path, err := globalConfigPath()
	if err != nil {
		return nil
	}
	cfg, ok, err := readConfigIfExists(path)
	if err != nil || !ok {
		return nil
	}
	aliases := make([]string, 0, len(cfg.ForeignSkills))
	for _, repo := range cfg.ForeignSkills {
		if repo.Repo != "" {
			aliases = append(aliases, repo.Repo)
		}
	}
	sort.Strings(aliases)
	return aliases
}

// completionKindNames enumerates the asset kinds present in the source root
// plus the built-in ones, deduplicated and sorted.
func completionKindNames() []string {
	path, err := globalConfigPath()
	if err != nil {
		return nil
	}
	cfg, ok, err := readConfigIfExists(path)
	if err != nil || !ok {
		return completionKinds
	}
	kinds := append([]string{}, completionKinds...)
	if strings.TrimSpace(cfg.SourceRoot) != "" {
		extra, err := allSourceKinds(cfg.SourceRoot)
		if err == nil {
			for _, k := range extra {
				if !stringSliceContains(kinds, k) {
					kinds = append(kinds, k)
				}
			}
		}
	}
	sort.Strings(kinds)
	return kinds
}

// --- bash -------------------------------------------------------------------

func bashCompletionScript() string {
	return fmt.Sprintf(`# bash completion for %[1]s
__%[1]s_groups() { %[1]s __complete groups 2>/dev/null; }
__%[1]s_repos() { %[1]s __complete repos 2>/dev/null; }
__%[1]s_kinds() { %[1]s __complete kinds 2>/dev/null; }
__%[1]s_agents() { echo "claude agents codex cursor gemini copilot"; }
__%[1]s_kind_names() { echo "skills rules agents commands"; }

_%[1]s() {
	local cur prev cword
	cur="${COMP_WORDS[COMP_CWORD]}"
	cword="$COMP_CWORD"
	prev=""
	if [[ "$cword" -gt 0 ]]; then
		prev="${COMP_WORDS[cword-1]}"
	fi
	COMPREPLY=()

	local l1="%[2]s"
	local flags_apply="--all --config --src --target --agent --git-exclude --no-git-exclude --force --dry-run --prune"
	local flags_link="--force --dry-run --config --src --target --agent --git-exclude --no-git-exclude"
	local flags_unlink="--all --dry-run --config --src --target --agent --git-exclude --no-git-exclude"
	local flags_json="--json"
	local flags_dry="--dry-run"
	local flags_group="--dry-run --git-exclude --no-git-exclude"
	local flags_doctor="--all-projects --fix --json --config --git-exclude --no-git-exclude"
	local flags_catalog="--query --json --src --config"
	local flags_remote="--ref --path --name --discover --sync"
	local flags_proxy="--proxy"

	if [[ "$cword" -le 1 ]]; then
		COMPREPLY=( $(compgen -W "$l1" -- "$cur") )
		return 0
	fi

	local cmd="${COMP_WORDS[1]}"
	case "$cmd" in
		init)
			case "$prev" in
				--src|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--proxy) COMPREPLY=() ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$flags_proxy --src --target --agent --git-exclude --no-git-exclude" -- "$cur") ) ;;
			esac ;;
		catalog|browse)
			case "$prev" in
				--query) COMPREPLY=() ;;
				--src|--config) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$(__%[1]s_kinds) $flags_catalog" -- "$cur") ) ;;
			esac ;;
		projects)
			local sub="${COMP_WORDS[2]:-}"
			if [[ "$sub" == "prune" || "$sub" == "forget" ]]; then
				COMPREPLY=( $(compgen -W "$flags_dry $flags_json" -- "$cur") )
			else
				COMPREPLY=( $(compgen -W "prune forget $flags_json" -- "$cur") )
			fi ;;
		doctor)
			case "$prev" in
				--config) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$flags_doctor" -- "$cur") ) ;;
			esac ;;
		completion)
			COMPREPLY=( $(compgen -W "bash zsh fish powershell" -- "$cur") ) ;;
		link|add)
			case "$prev" in
				--config|--src|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$(__%[1]s_kinds) $flags_link" -- "$cur") ) ;;
			esac ;;
		unlink|remove|rm|clean)
			case "$prev" in
				--config|--src|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$(__%[1]s_kinds) $flags_unlink" -- "$cur") ) ;;
			esac ;;
		import)
			case "$prev" in
				--config|--src|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$(__%[1]s_groups) $flags_link" -- "$cur") ) ;;
			esac ;;
		unimport)
			case "$prev" in
				--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$(__%[1]s_groups) $flags_group --target --agent" -- "$cur") ) ;;
			esac ;;
		sync)
			COMPREPLY=( $(compgen -W "$(__%[1]s_groups) $flags_group" -- "$cur") ) ;;
		remote)
			local sub="${COMP_WORDS[2]:-}"
			if [[ "$cword" -le 2 ]]; then
				COMPREPLY=( $(compgen -W "list ls add remove rm pin unpin" -- "$cur") )
			else
				case "$sub" in
					add)
						case "$prev" in
							--ref|--path|--name) COMPREPLY=() ;;
							*) COMPREPLY=( $(compgen -W "$flags_remote" -- "$cur") ) ;;
						esac ;;
					remove|rm)
						COMPREPLY=( $(compgen -W "$(__%[1]s_repos) --path" -- "$cur") ) ;;
					pin)
						if [[ "$cword" -eq 3 ]]; then
							COMPREPLY=( $(compgen -W "$(__%[1]s_repos)" -- "$cur") )
						else
							COMPREPLY=()
						fi ;;
					unpin)
						case "$prev" in
							--ref) COMPREPLY=() ;;
							*) COMPREPLY=( $(compgen -W "$(__%[1]s_repos) --ref" -- "$cur") ) ;;
						esac ;;
					*)
						COMPREPLY=() ;;
				esac
			fi ;;
		group)
			local sub="${COMP_WORDS[2]:-}"
			case "$sub" in
				show)
					COMPREPLY=( $(compgen -W "$(__%[1]s_groups)" -- "$cur") ) ;;
				add)
					case "$prev" in
						--kind) COMPREPLY=( $(compgen -W "$(__%[1]s_kind_names)" -- "$cur") ) ;;
						*) COMPREPLY=( $(compgen -W "--no-validate --kind $(__%[1]s_groups)" -- "$cur") ) ;;
					esac ;;
				remove|rm)
					case "$prev" in
						--kind) COMPREPLY=( $(compgen -W "$(__%[1]s_kind_names)" -- "$cur") ) ;;
						*) COMPREPLY=( $(compgen -W "--kind $(__%[1]s_groups)" -- "$cur") ) ;;
					esac ;;
				delete|del)
					COMPREPLY=( $(compgen -W "$(__%[1]s_groups)" -- "$cur") ) ;;
				*)
					COMPREPLY=( $(compgen -W "list ls show add remove rm delete del" -- "$cur") ) ;;
			esac ;;
		update)
			local sub="${COMP_WORDS[2]:-}"
			if [[ "$sub" == "remote-skills" && "$cword" -ge 3 ]]; then
				COMPREPLY=( $(compgen -W "$(__%[1]s_repos)" -- "$cur") )
			else
				COMPREPLY=( $(compgen -W "remote-skills" -- "$cur") )
			fi ;;
		apply)
			case "$prev" in
				--config|--src|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "$flags_apply" -- "$cur") ) ;;
			esac ;;
		status|list|ls)
			case "$prev" in
				--config|--target) COMPREPLY=( $(compgen -f -- "$cur") ) ;;
				--agent) COMPREPLY=( $(compgen -W "$(__%[1]s_agents)" -- "$cur") ) ;;
				*) COMPREPLY=( $(compgen -W "--config --target --agent" -- "$cur") ) ;;
			esac ;;
		version|--version|-v|help|--help|-h)
			COMPREPLY=() ;;
		__complete)
			COMPREPLY=() ;;
		*)
			COMPREPLY=( $(compgen -W "$l1" -- "$cur") ) ;;
	esac
}
complete -F _%[1]s %[1]s
`, appName, strings.Join(completionL1Commands, " "))
}

// --- zsh --------------------------------------------------------------------

func zshCompletionScript() string {
	return fmt.Sprintf(`#compdef %[1]s
# zsh completion for %[1]s
__%[1]s_groups() { %[1]s __complete groups 2>/dev/null; }
__%[1]s_repos() { %[1]s __complete repos 2>/dev/null; }
__%[1]s_kinds() { %[1]s __complete kinds 2>/dev/null; }
__%[1]s_agents() { echo "claude agents codex cursor gemini copilot"; }
__%[1]s_kind_names() { echo "skills rules agents commands"; }

_%[1]s() {
	local -a l1
	l1=(
		'init:initialize agstow state for a library'
		'apply:link declared assets into the target root'
		'import:subscribe the project to a skill group'
		'unimport:unsubscribe the project from a skill group'
		'sync:refresh links after group changes'
		'link:link assets into the target root'
		'add:alias of link'
		'unlink:remove managed links'
		'remove:alias of unlink'
		'rm:alias of unlink'
		'clean:alias of unlink'
		'status:show managed link status'
		'list:alias of status'
		'ls:alias of status'
		'catalog:read-only asset inventory'
		'browse:alias of catalog'
		'projects:inspect registered projects'
		'doctor:one-shot health diagnostics'
		'remote:manage third-party skill repositories'
		'group:manage skill groups'
		'update:update third-party skill caches'
		'completion:print a shell completion script'
		'version:print the agstow version'
		'help:print the usage message'
	)
	_arguments -C \
		'1:cmd:->cmds' \
		'*::arg:->args'

	case $state in
		cmds)
			_describe -t commands 'agstow command' l1
			;;
		args)
			# With _arguments -C the command name has already been shifted out
			# of $words: $words[1] is the subcommand, $words[2] its first arg.
			# Second-level containers (projects/group/remote/update) shift their
			# subcommand out again before dispatching so projects prune and
			# friends reach their own _arguments spec.
			local cmd="${words[1]}"
			case $cmd in
				catalog|browse)
					local -a kinds
					kinds=($(__%[1]s_kinds))
					_arguments \
						'--query[filter keyword]:query:' \
						'--json[JSON output]' \
						'--src[source root]:path:_files -/' \
						'--config[config path]:path:_files' \
						'1:kind:($kinds)'
					;;
				projects)
					if [[ ${#words} -ge 2 && ( "${words[2]}" == prune || "${words[2]}" == forget ) ]]; then
						shift words
						(( CURRENT-- ))
						_arguments '--dry-run[preview only]' '--json[JSON output]'
					else
						local -a sub
						sub=('prune:clean stale project state dirs' 'forget:remove one project registration')
						_describe -t subcmds 'projects subcommand' sub
						_arguments '--json[JSON output]'
					fi
					;;
				doctor)
					_arguments '--all-projects[check every registered project]' '--fix[safe auto-repair]' '--json[JSON output]' '--config[external config]:path:_files' '--git-exclude[enable git exclude repairs]' '--no-git-exclude[disable git exclude repairs]'
					;;
				completion)
					_arguments '1:shell:(bash zsh fish powershell)'
					;;
				link|add)
					local -a kinds
					kinds=($(__%[1]s_kinds))
					_arguments '--force[replace symlinks]' '--dry-run[preview only]' '--config[config path]:path:_files' '--src[source root]:path:_files -/' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]' '1:kind:($kinds)'
					;;
				unlink|remove|rm|clean)
					local -a kinds
					kinds=($(__%[1]s_kinds))
					_arguments '--all[unlink all]' '--dry-run[preview only]' '--config[config path]:path:_files' '--src[source root]:path:_files -/' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]' '1:kind:($kinds)'
					;;
				import)
					local -a grps
					grps=($(__%[1]s_groups))
					_arguments '--force[replace symlinks]' '--dry-run[preview only]' '--config[config path]:path:_files' '--src[source root]:path:_files -/' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]' '1:group:($grps)'
					;;
				unimport)
					local -a grps
					grps=($(__%[1]s_groups))
					_arguments '--dry-run[preview only]' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]' '1:group:($grps)'
					;;
				sync)
					local -a grps
					grps=($(__%[1]s_groups))
					_arguments '--dry-run[preview only]' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]' '1:group:($grps)'
					;;
				remote)
					if [[ ${#words} -ge 2 && "${words[2]}" == add ]]; then
						shift words
						(( CURRENT-- ))
						_arguments '--ref[git ref]:ref:' '--path[selector]:selector:' '--name[skill name]:name:' '--discover[auto-discover SKILL.md paths]' '--sync[sync after add]' '1:alias:' '2:url:_urls'
					elif [[ ${#words} -ge 2 && ( "${words[2]}" == remove || "${words[2]}" == rm ) ]]; then
						shift words
						(( CURRENT-- ))
						local -a reps
						reps=($(__%[1]s_repos))
						_arguments '--path[selector]:selector:' '1:alias:($reps)'
					elif [[ ${#words} -ge 2 && "${words[2]}" == pin ]]; then
						shift words
						(( CURRENT-- ))
						local -a reps
						reps=($(__%[1]s_repos))
						_arguments '1:alias:($reps)' '2:commit-or-tag:'
					elif [[ ${#words} -ge 2 && "${words[2]}" == unpin ]]; then
						shift words
						(( CURRENT-- ))
						local -a reps
						reps=($(__%[1]s_repos))
						_arguments '--ref[update git ref]:ref:' '1:alias:($reps)'
					else
						local -a subs
						subs=('list:list repositories' 'ls:list repositories' 'add:add repository' 'remove:remove repository' 'rm:remove repository' 'pin:pin repository to commit or tag' 'unpin:clear repository pin')
						_describe -t rcmds 'remote subcommand' subs
					fi
					;;
				group)
					if [[ ${#words} -ge 2 ]]; then
						shift words
						(( CURRENT-- ))
					fi
					local -a grps
					grps=($(__%[1]s_groups))
					case "${words[1]}" in
						show) _arguments '1:group:($grps)' ;;
						add) _arguments '--no-validate[skip validation]' '--kind[asset kind]:kind:($(__%[1]s_kind_names))' '1:group:($grps)' '*:selector:' ;;
						remove|rm) _arguments '--kind[asset kind]:kind:($(__%[1]s_kind_names))' '1:group:($grps)' '*:selector:' ;;
						delete|del) _arguments '1:group:($grps)' ;;
						list|ls) _arguments '1:group:($grps)' ;;
						*) local -a subs
							subs=('list:list groups' 'ls:list groups' 'show:show skills in a group' 'add:add selectors' 'remove:remove selectors' 'rm:remove selectors' 'delete:delete a group' 'del:delete a group')
							_describe -t gcmds 'group subcommand' subs
							;;
					esac
					;;
				update)
					if [[ ${#words} -ge 2 && "${words[2]}" == remote-skills ]]; then
						shift words
						(( CURRENT-- ))
						local -a reps
						reps=($(__%[1]s_repos))
						_arguments '*:alias:($reps)'
					else
						_arguments '1:target:(remote-skills)'
					fi
					;;
				init)
					_arguments '--src[library root]:path:_files -/' '--target[target root]:path:_files -/' '--agent[default target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management by default]' '--no-git-exclude[disable git exclude management by default]' '--proxy[proxy url]:url:'
					;;
				apply)
					_arguments '--all[apply all]' '--force[replace symlinks]' '--dry-run[preview only]' '--prune[remove undeclared]' '--config[config path]:path:_files' '--src[source root]:path:_files -/' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))' '--git-exclude[enable git exclude management]' '--no-git-exclude[disable git exclude management]'
					;;
				status|list|ls)
					_arguments '--config[config path]:path:_files' '--target[target root]:path:_files -/' '--agent[target agents]:agent:($(__%[1]s_agents))'
					;;
			esac
			;;
	esac
}
`, appName)
}

// --- fish -------------------------------------------------------------------

func fishCompletionScript() string {
	return fmt.Sprintf(`# fish completion for %[1]s
complete -c %[1]s -f

complete -c %[1]s -n '__fish_use_subcommand' -a 'init apply import unimport sync link add unlink remove rm clean status list ls catalog browse projects doctor remote group update completion version help'

# Scope guard: none of the first-level asset/group/project commands may leak
# into the second-level containers (remote/group/projects/update), whose
# subcommands share words like add/list/remove. Inlined per-predicate below
# (fish set -l inside -n strings does not expand), spelled out for clarity:
#   not __fish_seen_subcommand_from remote group projects update doctor completion

complete -c %[1]s -n '__fish_seen_subcommand_from catalog browse; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l query -d 'filter keyword'
complete -c %[1]s -n '__fish_seen_subcommand_from catalog browse; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l json -d 'JSON output'
complete -c %[1]s -n '__fish_seen_subcommand_from catalog browse; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'source root' -r -a '(__fish_complete_directories)'
complete -c %[1]s -n '__fish_seen_subcommand_from catalog browse; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from catalog browse; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_kinds)' -d kind

complete -c %[1]s -n '__fish_seen_subcommand_from projects; and not __fish_seen_subcommand_from prune forget; and test (count (commandline -opc)) -eq 2' -a 'prune' -d 'clean stale state dirs'
complete -c %[1]s -n '__fish_seen_subcommand_from projects; and not __fish_seen_subcommand_from prune forget; and test (count (commandline -opc)) -eq 2' -a 'forget' -d 'forget one project'
complete -c %[1]s -n '__fish_seen_subcommand_from projects; and not __fish_seen_subcommand_from prune forget' -l json -d 'JSON output'
complete -c %[1]s -n '__fish_seen_subcommand_from projects; and __fish_seen_subcommand_from prune forget' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from projects; and __fish_seen_subcommand_from prune forget' -l json -d 'JSON output'

complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l all-projects -d 'check all projects'
complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l fix -d 'safe auto-repair'
complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l json -d 'JSON output'
complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l config -d 'external config' -r
complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l git-exclude -d 'enable git exclude repairs'
complete -c %[1]s -n '__fish_seen_subcommand_from doctor; and not __fish_seen_subcommand_from remote group projects update' -l no-git-exclude -d 'disable git exclude repairs'

complete -c %[1]s -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish powershell' -d shell

complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_kinds)' -d kind
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l force -d 'replace symlinks'
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'source root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from link add; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_kinds)' -d kind
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l all -d 'unlink all'
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'source root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from unlink remove rm clean; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_groups)' -d group
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l force -d 'replace symlinks'
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'source root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from import; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_groups)' -d group
complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from unimport; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from sync; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__%[1]s_groups)' -d group
complete -c %[1]s -n '__fish_seen_subcommand_from sync; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from sync; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from sync; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from status list ls; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'

function __%[1]s_agents
	printf '%%s\n' claude agents codex cursor gemini copilot
end
function __%[1]s_kind_names
	printf '%%s\n' skills rules agents commands
end

complete -c %[1]s -n '__fish_seen_subcommand_from remote; and test (count (commandline -opc)) -eq 2' -a 'list ls add remove rm pin unpin'
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from remove rm; and test (count (commandline -opc)) -eq 3' -a '(__%[1]s_repos)' -d alias
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from remove rm; and not __fish_seen_subcommand_from add' -l path -d 'selector' -r
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from pin; and test (count (commandline -opc)) -eq 3' -a '(__%[1]s_repos)' -d alias
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from unpin; and test (count (commandline -opc)) -eq 3' -a '(__%[1]s_repos)' -d alias
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from unpin' -l ref -d 'update git ref' -r
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import' -l ref -d 'git ref' -r
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import' -l path -d 'selector' -r
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import' -l name -d 'skill name' -r
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import' -l discover -d 'auto-discover SKILL.md paths'
complete -c %[1]s -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import' -l sync -d 'sync after add'

complete -c %[1]s -n '__fish_seen_subcommand_from group; and test (count (commandline -opc)) -eq 2' -a 'list ls show add remove rm delete del'
complete -c %[1]s -n '__fish_seen_subcommand_from group; and __fish_seen_subcommand_from show remove rm delete del; and test (count (commandline -opc)) -eq 3' -a '(__%[1]s_groups)' -d group
complete -c %[1]s -n '__fish_seen_subcommand_from group; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from remote link unlink import; and test (count (commandline -opc)) -eq 3' -a '(__%[1]s_groups)' -d group
complete -c %[1]s -n '__fish_seen_subcommand_from group; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from remote link unlink import' -l no-validate -d 'skip validation'
complete -c %[1]s -n '__fish_seen_subcommand_from group; and __fish_seen_subcommand_from add remove rm; and not __fish_seen_subcommand_from remote link unlink import' -l kind -d 'asset kind' -r -a '(__%[1]s_kind_names)'

complete -c %[1]s -n '__fish_seen_subcommand_from update; and not __fish_seen_subcommand_from remote-skills' -a 'remote-skills' -d target
complete -c %[1]s -n '__fish_seen_subcommand_from update; and __fish_seen_subcommand_from remote-skills' -a '(__%[1]s_repos)' -d alias

complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'library root' -r -a '(__fish_complete_directories)'
complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'default target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management by default'
complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management by default'
complete -c %[1]s -n '__fish_seen_subcommand_from init; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l proxy -d 'proxy url' -r

complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l all -d 'apply all'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l force -d 'replace symlinks'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l dry-run -d 'preview only'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l prune -d 'remove undeclared'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l src -d 'source root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l agent -d 'target agents' -r -a '(__%[1]s_agents)'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l git-exclude -d 'enable git exclude management'
complete -c %[1]s -n '__fish_seen_subcommand_from apply; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l no-git-exclude -d 'disable git exclude management'

complete -c %[1]s -n '__fish_seen_subcommand_from status list ls; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l config -d 'config path' -r
complete -c %[1]s -n '__fish_seen_subcommand_from status list ls; and not __fish_seen_subcommand_from remote group projects update doctor completion' -l target -d 'target root' -r

function __%[1]s_groups
	%[1]s __complete groups 2>/dev/null
end
function __%[1]s_repos
	%[1]s __complete repos 2>/dev/null
end
function __%[1]s_kinds
	%[1]s __complete kinds 2>/dev/null
end
`, appName)
}

// --- powershell -------------------------------------------------------------

func powershellCompletionScript() string {
	return fmt.Sprintf(`# powershell completion for %[1]s
Register-ArgumentCompleter -CommandName %[1]s -ScriptBlock {
	param($wordToComplete, $commandAst, $cursorPosition)
	$commands = @('%[2]s')
	$elems = @($commandAst.CommandElements)
	$cmd = ''
	$sub = ''
	if ($elems.Count -ge 2) { $cmd = [string]$elems[1].Extent.Text }
	if ($elems.Count -ge 3) { $sub = [string]$elems[2].Extent.Text }

	function agstow-list([string]$cat) {
		%[1]s __complete $cat 2>$null
	}
	function agstow-emit($cands, [string]$word) {
		@($cands) | Where-Object { $_ -like "$word*" } | Sort-Object -Unique | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_) }
	}
	$prev = ''
	if ($wordToComplete -eq '') {
		# Cursor sits at the start of a new (empty) word after a space: the
		# LAST element is the previous word (--agent <TAB> must see --agent,
		# not import).
		if ($elems.Count -ge 1) { $prev = [string]$elems[$elems.Count - 1].Extent.Text }
	} elseif ($elems.Count -ge 2) {
		# Currently typing a word: the previous word is one element back.
		$prev = [string]$elems[$elems.Count - 2].Extent.Text
	}

	# Flag-value completion: after --agent offer the preset names; after
	# --kind (group add/remove) offer the kind names — before command names.
	if ($prev -eq '--agent') {
		agstow-emit @('claude','agents','codex','cursor','gemini','copilot') $wordToComplete
		return
	}
	if ($cmd -eq 'group' -and $sub -in @('add','remove','rm') -and $prev -eq '--kind') {
		agstow-emit @('skills','rules','agents','commands') $wordToComplete
		return
	}

	# Top level only while the first command word is still being typed: either
	# no command word yet, or one exists and it is partially typed. A trailing
	# space ("agstow doctor ") yields an empty $wordToComplete with two
	# elements and MUST fall through to the subcommand branches below.
	if ($elems.Count -le 1 -or ($elems.Count -eq 2 -and $wordToComplete -ne '' -and -not $cmd.StartsWith('-'))) {
		agstow-emit $commands $wordToComplete
		return
	}

	# Dynamic candidates are fetched lazily, only in the branches that need
	# them, so plain top-level completion never shells out to agstow.
	switch ($cmd) {
		{ $_ -in @('catalog','browse') } {
			$kinds = @(agstow-list kinds)
			agstow-emit (@('--query','--json','--src','--config') + $kinds) $wordToComplete
		}
		'projects' {
			$cands = @('prune','forget','--json')
			if ($sub -in @('prune','forget')) { $cands = @('--dry-run','--json') }
			agstow-emit $cands $wordToComplete
		}
		'doctor' {
			agstow-emit @('--all-projects','--fix','--json','--config','--git-exclude','--no-git-exclude') $wordToComplete
		}
		'completion' {
			agstow-emit @('bash','zsh','fish','powershell') $wordToComplete
		}
		{ $_ -in @('import') } {
			$groups = @(agstow-list groups)
			agstow-emit ($groups + @('--force','--dry-run','--config','--src','--target','--agent','--git-exclude','--no-git-exclude')) $wordToComplete
		}
		{ $_ -in @('unimport') } {
			$groups = @(agstow-list groups)
			agstow-emit ($groups + @('--dry-run','--target','--agent','--git-exclude','--no-git-exclude')) $wordToComplete
		}
		{ $_ -eq 'sync' } {
			$groups = @(agstow-list groups)
			agstow-emit ($groups + @('--dry-run','--git-exclude','--no-git-exclude')) $wordToComplete
		}
		{ $_ -in @('link','add') } {
			$kinds = @(agstow-list kinds)
			agstow-emit ($kinds + @('--force','--dry-run','--config','--src','--target','--agent','--git-exclude','--no-git-exclude')) $wordToComplete
		}
		{ $_ -in @('unlink','remove','rm','clean') } {
			$kinds = @(agstow-list kinds)
			agstow-emit ($kinds + @('--all','--dry-run','--config','--src','--target','--agent','--git-exclude','--no-git-exclude')) $wordToComplete
		}
		'remote' {
			$cands = @()
			$inSubArgs = ($elems.Count -ge 4 -or ($elems.Count -eq 3 -and $wordToComplete -eq ''))
			if ($inSubArgs -and $sub -eq 'add') { $cands = @('--ref','--path','--name','--discover','--sync') }
			elseif ($inSubArgs -and $sub -in @('remove','rm')) {
				$repos = @(agstow-list repos)
				$cands = $repos + @('--path')
			}
			elseif ($inSubArgs -and $sub -eq 'pin') {
				if ($elems.Count -eq 3 -or ($elems.Count -eq 4 -and $wordToComplete -ne '')) {
					$cands = @(agstow-list repos)
				}
			}
			elseif ($inSubArgs -and $sub -eq 'unpin') {
				if ($prev -eq '--ref') { $cands = @() }
				else {
					$repos = @(agstow-list repos)
					$cands = $repos + @('--ref')
				}
			}
			elseif (-not $inSubArgs) { $cands = @('list','ls','add','remove','rm','pin','unpin') }
			agstow-emit $cands $wordToComplete
		}
		'group' {
			$cands = @('list','ls','show','add','remove','rm','delete','del')
			if ($sub -eq 'add') {
				$groups = @(agstow-list groups)
				# Kind names are only completed after --kind (handled above);
				# they must not pollute the default position-argument candidates.
				$cands = $groups + @('--no-validate','--kind')
			}
			elseif ($sub -in @('show','remove','rm','delete','del')) {
				$groups = @(agstow-list groups)
				if ($sub -in @('remove','rm')) { $cands = $groups + @('--kind') }
				else { $cands = $groups }
			}
			agstow-emit $cands $wordToComplete
		}
		'update' {
			if ($sub -eq 'remote-skills' -and ($elems.Count -ge 4 -or ($elems.Count -eq 3 -and $wordToComplete -eq ''))) {
				$repos = @(agstow-list repos)
				agstow-emit $repos $wordToComplete
			} else {
				agstow-emit @('remote-skills') $wordToComplete
			}
		}
		'init' {
			agstow-emit @('--src','--target','--agent','--git-exclude','--no-git-exclude','--proxy') $wordToComplete
		}
		'apply' {
			agstow-emit @('--all','--force','--dry-run','--prune','--config','--src','--target','--agent','--git-exclude','--no-git-exclude') $wordToComplete
		}
		{ $_ -in @('status','list','ls') } {
			agstow-emit @('--config','--target','--agent') $wordToComplete
		}
		default {
			# version/help and unknown commands accept no flags: nothing to
			# advertise.
		}
	}
}
`, appName, strings.Join(completionL1Commands, "','"))
}
