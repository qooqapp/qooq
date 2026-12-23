package skills

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// detectWith runs `cloud-deploy.sh detect` with a stub qooq CLI whose
// `auth status` prints out and exits rc. The stub's argv is appended to a log
// so a test can see which commands the script asked for.
func detectWith(t *testing.T, env []string, out string, rc int) (string, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	stub := filepath.Join(dir, "qooq")
	body := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" +
		"case \"$1\" in\n" +
		"  project) exit 0;;\n" +
		"  auth) printf '%s\\n' '" + strings.ReplaceAll(out, "'", `'\''`) + "'; exit " + string(rune('0'+rc)) + ";;\n" +
		"esac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "qooq-deploy/scripts/cloud-deploy.sh", "detect")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "QOOQ_CLI=" + stub}, env...)
	res, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detect: %v\n%s", err, res)
	}
	calls, _ := os.ReadFile(log)
	return string(res), string(calls)
}

func TestCloudDetectWithAnEnvTokenAsksAuthStatus(t *testing.T) {
	envTok := []string{"QOOQ_CONTROL_TOKEN=fake-token-0123456789"} // no QOOQ_ACCOUNT on purpose

	// Signed in (the account line is the answer).
	out, calls := detectWith(t, envTok, "https://cloud.example.test\n  using    QOOQ_CONTROL_TOKEN\n  account  acme (Acme, org)", 0)
	if !strings.Contains(out, "CLOUD=ready") || !strings.Contains(out, "ACCOUNT=acme") {
		t.Errorf("success: %s", out)
	}
	if !strings.Contains(calls, "auth status") {
		t.Errorf("the script never asked `qooq auth status`: %q", calls)
	}

	// A rejected token is a credentials problem, not an outage.
	out, _ = detectWith(t, envTok, "QOOQ_CONTROL_TOKEN is not accepted by https://cloud.example.test (expired, revoked)", 1)
	if !strings.Contains(out, "CLOUD=not_signed_in") || strings.Contains(out, "unreachable") {
		t.Errorf("not accepted, exit 1: %s", out)
	}
	// Same text with exit 0 and no account line.
	out, _ = detectWith(t, envTok, "https://cloud.example.test\n  using    QOOQ_CONTROL_TOKEN\n  QOOQ_CONTROL_TOKEN is not accepted", 0)
	if !strings.Contains(out, "CLOUD=not_signed_in") || !strings.Contains(out, "QOOQ_CONTROL_TOKEN") {
		t.Errorf("not accepted, exit 0: %s", out)
	}
	// The server could not name an account.
	out, _ = detectWith(t, envTok, "an API token is given but no account is named: set QOOQ_ACCOUNT", 1)
	if !strings.Contains(out, "CLOUD=not_signed_in") {
		t.Errorf("no account: %s", out)
	}
	// Anything else is an outage.
	out, _ = detectWith(t, envTok, "dial tcp: connection refused", 1)
	if !strings.Contains(out, "CLOUD=unreachable") {
		t.Errorf("outage: %s", out)
	}
	// Without a token in the environment a rejected-sounding failure stays an outage.
	out, _ = detectWith(t, nil, "is not accepted", 1)
	if !strings.Contains(out, "CLOUD=unreachable") {
		t.Errorf("no env token: %s", out)
	}
	if strings.Contains(out, "fake-token") {
		t.Errorf("token leaked: %s", out)
	}
}
