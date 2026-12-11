package cli

// M4 regression: the PowerShell $prev computation must distinguish an empty
// $wordToComplete (cursor after a space — prev is the LAST element) from a
// partially typed word (prev is one element back), and group add/remove
// candidates must not unconditionally mix kind names in. The bash unimport
// candidates must advertise --agent.

import (
	"strings"
	"testing"
)

func TestPowerShellPrevComputesFromLastElementOnEmptyWord(t *testing.T) {
	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ps, "if ($wordToComplete -eq '')") {
		t.Fatal("powershell $prev must branch on empty $wordToComplete (cursor after a space)")
	}
	if !strings.Contains(ps, "$elems[$elems.Count - 1].Extent.Text") {
		t.Fatal("empty-word branch must read the LAST element as $prev")
	}
	if !strings.Contains(ps, "$elems[$elems.Count - 2].Extent.Text") {
		t.Fatal("typing branch must read one element back as $prev")
	}
}

func TestPowerShellGroupCandidatesExcludeBareKindNames(t *testing.T) {
	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(ps, "\n") {
		if strings.Contains(line, "$cands = $groups + @(") {
			for _, kind := range []string{"skills", "rules", "agents", "commands"} {
				if strings.Contains(line, "'"+kind+"'") {
					t.Fatalf("group candidates line must not mix kind names: %s", strings.TrimSpace(line))
				}
			}
		}
	}
	if !strings.Contains(ps, "$prev -eq '--kind'") {
		t.Fatal("kind names must only complete after --kind")
	}
}

func TestBashUnimportAdvertisesAgentFlag(t *testing.T) {
	bash, err := captureStdout(t, func() error { return cmdCompletion([]string{"bash"}) })
	if err != nil {
		t.Fatal(err)
	}
	// The unimport case branch must offer --agent both as a flag candidate
	// and as a value trigger for preset names.
	if !strings.Contains(bash, "unimport)\n") {
		t.Fatal("bash script must have an unimport branch")
	}
	idx := strings.Index(bash, "unimport)\n")
	branch := bash[idx : idx+400]
	if !strings.Contains(branch, "--agent") {
		t.Fatalf("bash unimport branch must advertise --agent:\n%s", branch)
	}
	if !strings.Contains(branch, `--agent) COMPREPLY=( $(compgen -W "$(__agstow_agents)" -- "$cur") )`) {
		t.Fatalf("bash unimport --agent must complete preset names:\n%s", branch)
	}
	if !strings.Contains(branch, `-- "$cur") ) ;; ;;`) && !strings.Contains(branch, `flags_group --target --agent`) {
		t.Fatalf("bash unimport default candidates must include --agent:\n%s", branch)
	}
}
