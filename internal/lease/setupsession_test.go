package lease

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// AsSetup must hand the command through unchanged, with BERTH_SESSION_KIND=setup in its environment and nowhere else.
func TestAsSetupKeepsTheCommandAndSetsTheKind(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake-session")
	script := "#!/bin/sh\nprintf 'kind=%s argc=%s\\n' \"${BERTH_SESSION_KIND:-}\" \"$#\"\nfor a in \"$@\"; do printf '[%s]\\n' \"$a\"; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	nasty := []string{"plain", "with space", "it's", `quo"te`, "$HOME", "`id`", "line\nbreak", "", "-e", "--"}
	cmd := AsSetup(append([]string{fake}, nasty...))
	if cmd[0] != "sh" || cmd[1] != "-c" || !strings.Contains(cmd[2], "BERTH_SESSION_KIND=setup") || cmd[3] != "_" {
		t.Fatalf("shape: %q", cmd[:4])
	}
	out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := "kind=setup argc=" + strconv.Itoa(len(nasty)) + "\n"
	for _, a := range nasty {
		want += "[" + a + "]\n"
	}
	if string(out) != want {
		t.Fatalf("arguments changed on the way:\n got %q\nwant %q", out, want)
	}
	// the variable is for berth-session only: a plain (user) command never carries it
	plain, err := exec.Command(fake, "x").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(plain), "kind= ") {
		t.Fatalf("a user session must not carry the kind: %q %v", plain, err)
	}
}

// Every place in the client that runs something through berth-session is classified here, as setup (berth's own purposes: the lease stays alive
// while it runs, but it is not the person's first shell) or user (the person's own session). A new call site fails this test until it is classified,
// and a setup one must go through AsSetup.
func TestEverySessionCallSiteIsClassified(t *testing.T) {
	setup := map[string]string{
		"leaseExec":      "init steps (internal/lease/init.go)",
		"stageEnv":       "variables staged for exec -e",
		"CopyFromWith":   "berth cp / sync / claude copies out of a lease",
		"CopyToWith":     "berth cp / sync copies into a lease",
		"LeaseHas":       "probe: is rsync (or another command) in the lease",
		"MkdirAll":       "sync destination folders",
		"putFile":        "claude: login and config files",
		"copyItems":      "claude: config pack, sessions, code",
		"leaseMarker":    "claude: the marker read",
		"kubePutCommand": "the kubeconfig of kube.eks pushed into the lease (kube.go; the command goes through AsSetup)",
		"pullInto":       "claude: pull-back of transcripts",
		"rsh":            "berth rsync's transport (internal/cli)",
		"remoteTree":     "delta copies: the listing of what the destination holds",
		"sendEntries":    "delta copies: the one stream of what differs (every call goes through AsSetup)",
		"execSetup":      "parallel copies: where to unpack, the commit and the abort (every call goes through AsSetup)",
		"uploadParallel": "parallel copies: one extract per stream, each through AsSetup",
	}
	user := map[string]string{
		"Exec":           "a person's command (berth exec CMD, berth run)",
		"script":         "berth top/logs/wait/kill: a person asking about their jobs",
		"RunJob":         "berth exec -d: starting a job (the job registers itself as a user session)",
		"var:loginShell": "berth exec with no command but variables or a directory: the person's login shell",
	}

	seen := map[string]string{} // function -> "setup"|"user"
	for _, dir := range []string{".", "../cli"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				name, usesSession, wrapped := declSessionUse(decl)
				if !usesSession {
					continue
				}
				kind := "user"
				if wrapped {
					kind = "setup"
				}
				seen[name] = kind
				switch {
				case setup[name] != "" && kind != "setup":
					t.Errorf("%s (%s) must run its session through AsSetup", name, f)
				case user[name] != "" && kind != "user":
					t.Errorf("%s (%s) is classified as a person's own session but wraps it in AsSetup", name, f)
				case setup[name] == "" && user[name] == "":
					t.Errorf("%s (%s) opens a berth-session and is not classified: add it to this test as setup (berth's own purposes) or user (the person's session)", name, f)
				}
			}
		}
	}
	var gone []string
	for n := range setup {
		if _, ok := seen[n]; !ok {
			gone = append(gone, n)
		}
	}
	for n := range user {
		if _, ok := seen[n]; !ok {
			gone = append(gone, n)
		}
	}
	sort.Strings(gone)
	if len(gone) > 0 {
		t.Errorf("classified but no longer found (renamed? update the table): %v", gone)
	}
}

// declSessionUse says whether a declaration mentions berth-session (the sessionBin constant or its literal path) outside the constant's own declaration,
// and whether it also calls AsSetup.
func declSessionUse(decl ast.Decl) (name string, uses, wrapped bool) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		name = d.Name.Name
	case *ast.GenDecl:
		if d.Tok == token.CONST {
			return "", false, false // the constant declarations themselves
		}
		for _, s := range d.Specs {
			if v, ok := s.(*ast.ValueSpec); ok && len(v.Names) > 0 {
				name = "var:" + v.Names[0].Name
			}
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if x.Name == "sessionBin" {
				uses = true
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING && x.Value == `"/opt/berth/berth-session"` {
				uses = true
			}
		case *ast.CallExpr:
			switch f := x.Fun.(type) {
			case *ast.Ident:
				if f.Name == "AsSetup" {
					wrapped = true
				}
			case *ast.SelectorExpr:
				if f.Sel.Name == "AsSetup" {
					wrapped = true
				}
			}
		}
		return true
	})
	return name, uses, wrapped
}
