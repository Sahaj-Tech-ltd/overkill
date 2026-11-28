package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestShellToolBashValidatorDeniesProcessSubstitution(t *testing.T) {
	sh := NewShellTool(WithShellBashValidation(true))
	in, _ := json.Marshal(map[string]string{"command": "diff <(ls) <(ls -a)"})
	_, err := sh.Execute(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "bash validator") {
		t.Fatalf("err = %v, want bash validator block", err)
	}
}

func TestShellToolBashValidatorOff(t *testing.T) {
	if NewShellTool(WithShellBashValidation(false)).bashValidate != nil {
		t.Fatal("validator installed while off")
	}
}

func TestPTYShellBashValidatorDenies(t *testing.T) {
	pt := NewPTYShellTool(t.TempDir(), WithBashSecurity(true))
	in, _ := json.Marshal(map[string]string{"command": "cat /proc/self/environ"})
	_, err := pt.Execute(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "bash validator") {
		t.Fatalf("err = %v, want bash validator block", err)
	}
}

func TestDefaultRegistryInstallsBashValidators(t *testing.T) {
	check := func(disable bool) {
		reg := NewDefaultRegistry(FactoryDeps{CWD: t.TempDir(), DisableBashValidators: disable})
		sh, ok := reg.tools["shell"].(*ShellTool)
		if !ok {
			t.Fatalf("shell tool is %T", reg.tools["shell"])
		}
		pt, ok := reg.tools["pty_shell"].(*PTYShellTool)
		if !ok {
			t.Fatalf("pty_shell tool is %T", reg.tools["pty_shell"])
		}
		if (sh.bashValidate != nil) == disable || (pt.bashValidate != nil) == disable {
			t.Fatalf("disable=%v: shell validator=%v pty validator=%v", disable, sh.bashValidate != nil, pt.bashValidate != nil)
		}
	}
	check(false)
	check(true)
}
