package policy

import "testing"

// The classifier is the whole difference between "every command on a server is a
// decision" and "the agent is quiet until it hurts something". These rows are the
// contract: innocent is proven innocent, and everything else is not.

func TestClassifyProvesReadOnly(t *testing.T) {
	for _, cmd := range []string{
		"ls", "ls -la /var/log", "cat /etc/hosts", "uptime", "ps aux",
		"df -h", "hostname", "git status", "git log --oneline", "ps aux 2>/dev/null",
		"ls 2>&1", "grep -r TODO . 2>/dev/null", "du -sh /var",
	} {
		risk, sev := Classify(cmd)
		if risk != RiskReadOnly {
			t.Errorf("Classify(%q) = %s/%s, want readonly — an inspection must not be held up", cmd, risk, sev)
		}
	}
}

func TestClassifyCatchesWritesTheNameHides(t *testing.T) {
	for _, cmd := range []string{
		"cat secret > /tmp/out", "echo x >> /etc/hosts", "ls > out.txt", "head -1 f >",
	} {
		risk, _ := Classify(cmd)
		if risk == RiskReadOnly {
			t.Errorf("Classify(%q) is readonly, want a write: a redirection is a file being changed", cmd)
		}
	}
}

func TestClassifyRefusesToJudgeWhatItCannotRead(t *testing.T) {
	for _, cmd := range []string{
		"sh -c 'rm -rf /'", "bash script.sh", "python -c 'import os'", "jq . f",
		"echo $(whoami)", "cat `ls`", "cat <<EOF", "awk '{system(\"rm x\")}' f",
	} {
		risk, _ := Classify(cmd)
		if risk != RiskOpaque {
			t.Errorf("Classify(%q) = %s, want opaque — the effect is inside text this never sees", cmd, risk)
		}
	}
}

func TestClassifySeverityOfTheUnrecoverable(t *testing.T) {
	for _, cmd := range []string{
		"rm -rf /var/lib/data", "dd if=/dev/zero of=/dev/sda", "shutdown -h now",
		"reboot", "kubectl delete ns prod", "docker compose down", "chmod -R 777 /",
	} {
		risk, sev := Classify(cmd)
		if risk != RiskMutating || sev != SeverityCritical {
			t.Errorf("Classify(%q) = %s/%s, want mutating/critical", cmd, risk, sev)
		}
	}
	for _, cmd := range []string{
		"systemctl restart nginx", "kill -9 4242", "apt install curl",
		"useradd bob", "mv a b", "crontab -e",
	} {
		risk, sev := Classify(cmd)
		if risk != RiskMutating || sev != SeverityHigh {
			t.Errorf("Classify(%q) = %s/%s, want mutating/high", cmd, risk, sev)
		}
	}
}

// A wrapper says who runs the command, not what it does. Judging only the head would
// make `sudo rm -rf /` an anonymous interpreter line — the opposite of what a
// confirmation dialog is for.
func TestClassifyPeelsWrappersWithoutLosingTheCommand(t *testing.T) {
	risk, sev := Classify("sudo rm -rf /")
	if risk != RiskMutating || sev != SeverityCritical {
		t.Fatalf("sudo rm -rf / = %s/%s, want mutating/critical", risk, sev)
	}
	// A wrapper over an inspection is still a privilege change, so it is a write.
	risk, sev = Classify("sudo ls /root")
	if risk == RiskReadOnly {
		t.Fatalf("sudo ls judged read-only (%s/%s) — becoming root is not looking", risk, sev)
	}
	if risk != RiskMutating || sev != SeverityHigh {
		t.Fatalf("sudo ls = %s/%s, want mutating/high", risk, sev)
	}
}

// A line is as dangerous as its worst segment, which is what makes `ls && rm -rf /`
// ask about the rm rather than about the ls.
func TestClassifyTakesTheWorstSegment(t *testing.T) {
	risk, sev := Classify("ls -la && rm -rf build")
	if risk != RiskMutating || sev != SeverityCritical {
		t.Fatalf("ls&&rm = %s/%s, want mutating/critical", risk, sev)
	}
	if risk, _ := Classify("uptime && df -h && hostname"); risk != RiskReadOnly {
		t.Fatalf("a chain of inspections = %s, want readonly", risk)
	}
}

// An unrecognised name is not innocent: the burden of proof is on the allowlist.
func TestClassifyDefaultsToMutating(t *testing.T) {
	risk, sev := Classify("deploy.sh --prod")
	if risk != RiskMutating || sev != SeverityLow {
		t.Fatalf("unknown command = %s/%s, want mutating/low", risk, sev)
	}
}
