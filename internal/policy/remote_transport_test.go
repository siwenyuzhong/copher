package policy

import (
	"strings"
	"testing"
)

// RemoteTransport is what stops the local shell from being a side door around the
// remote inventory: a line that reaches another machine has to be authorized as the
// remote command it is, under a host-named resource that carries no secret.
func TestRemoteTransportReadsTheShapesModelsType(t *testing.T) {
	cases := []struct {
		line     string
		wantHost string
		// wantRemote is the far side's command line; "" names the interactive or
		// byte-moving shapes whose effect the line itself cannot show.
		wantRemote string
		wantOK     bool
	}{
		// The incident: a password-carrying sshpass wrapping a read-only query.
		{"sshpass -p '5Msecret' ssh root@203.0.113.10 'df -h && df -i'", "203.0.113.10", "df -h && df -i", true},
		{"sshpass -p 5Msecret ssh 203.0.113.10 uptime", "203.0.113.10", "uptime", true},
		{"sshpass -p'5Msecret' ssh host cmd", "host", "cmd", true},
		{"sshpass --password=5Msecret ssh host cmd", "host", "cmd", true},
		{"sshpass -e ssh host cmd", "host", "cmd", true},
		// Plain ssh, with and without value flags.
		{"ssh prod-web df -h", "prod-web", "df -h", true},
		{"ssh -p 2222 -i ~/.ssh/id_ed25519 root@prod-web 'systemctl restart nginx'", "prod-web", "systemctl restart nginx", true},
		{"ssh -o StrictHostKeyChecking=no host cat /etc/hostname", "host", "cat /etc/hostname", true},
		{"ssh 'prod-web' uptime", "prod-web", "uptime", true},
		// The model that names the machine in an option and writes the command where
		// ssh reads a hostname. OpenSSH connects to HostName whatever the slot says,
		// and a slot carrying a space is refused with "hostname contains invalid
		// characters" — so the quoted words are the command, under the named address.
		{`ssh -o HostName=203.0.113.10 -o StrictHostKeyChecking=no "df -h" 2>&1`, "203.0.113.10", "df -h 2>&1", true},
		{`ssh -oHostName=203.0.113.10 "df -h"`, "203.0.113.10", "df -h", true},
		// Both halves present: the address, not the alias, is the machine an approval
		// names, and the slot's word is a name ssh matches config by — never a command.
		{`ssh -o HostName=203.0.113.10 staging uptime`, "203.0.113.10", "uptime", true},
		{`ssh -o HostName=203.0.113.10 'prod-web' uptime`, "203.0.113.10", "uptime", true},
		// An ssh destination with a bare word behind it names a machine and runs
		// nothing: ssh puts the first non-flag word in the host slot.
		{`ssh -o HostName=203.0.113.10 uptime`, "203.0.113.10", "", true},
		// The same word quoted is a string the model wrapped to be run.
		{`ssh -o HostName=203.0.113.10 "uptime"`, "203.0.113.10", "uptime", true},
		// A value that expands into something else is not a name to approve under.
		{`ssh -o HostName=%h alias uptime`, "alias", "uptime", true},
		{`ssh -o "UserKnownHostsFile=/dev/null" 203.0.113.10 uptime`, "203.0.113.10", "uptime", true},
		// sftp has no command line: the address in an option and nothing readable in
		// the slot is a session opened on that machine, effect unreadable.
		{`sftp -o HostName=203.0.113.10 "cd /incoming"`, "203.0.113.10", "", true},
		// Interactive: an effect no text can show.
		{"ssh prod-web", "prod-web", "", true},
		{"ssh -t prod-web", "prod-web", "", true},
		{"sftp prod-web", "prod-web", "", true},
		{"sftp -P 2222 user@prod-web:/incoming", "prod-web", "", true},
		// File movers: one host:path names the machine either way.
		{"scp report.txt prod-web:/tmp/", "prod-web", "", true},
		{"scp -r prod-web:/var/log ./logs", "prod-web", "", true},
		{"rsync -az ./build prod-web:/srv/app/", "prod-web", "", true},
		{"rsync -avz rsync://mirror.example/debian ./mirror", "mirror.example", "", true},
		{"scp user@host:/a/b ./c", "host", "", true},
		// Wrappers in front.
		{"sudo ssh prod-web uptime", "prod-web", "uptime", true},
		{"sudo -u deploy ssh prod-web uptime", "prod-web", "uptime", false}, // -u eats ssh: give up, the local path asks
		{"ssh /usr/bin/../bin/ssh host cmd", "host", "", false},
		{"env prod-web uptime", "", "", false},

		// Not remote lines.
		{"ls -la", "", "", false},
		{"df -h", "", "", false},
		{"scp a.txt b.txt", "", "", false},
		{"scp a:2 b", "", "", false}, // a single letter is not a machine
		{"rsync ./src ./dst", "", "", false},
		{"cat notes.txt | grep disk", "", "", false},
		{"", "", "", false},
		{"ssh", "", "", false},
		{"sshpass -p", "", "", false},
	}
	for _, c := range cases {
		host, remote, label, _, ok := RemoteTransport(c.line)
		if ok != c.wantOK {
			t.Errorf("%q: ok = %v, want %v (host=%q remote=%q)", c.line, ok, c.wantOK, host, remote)
			continue
		}
		if !ok {
			continue
		}
		if host != c.wantHost {
			t.Errorf("%q: host = %q, want %q", c.line, host, c.wantHost)
		}
		if remote != c.wantRemote {
			t.Errorf("%q: remote = %q, want %q", c.line, remote, c.wantRemote)
		}
		// The label renders the line for a resource, and it must never carry the
		// secret the line did: sshpass and its password are peeled before joining.
		if strings.Contains(label, "5Msecret") || strings.Contains(label, "sshpass") {
			t.Errorf("%q: label leaks the credential: %q", c.line, label)
		}
	}
}

// The routed command has to land on the same action and the same host-named
// resource as the identical command typed through the `host` argument — an
// approval for one spelling answering for the other is the point of the routing.
func TestRemoteTransportRoundsIntoRemoteAuthorization(t *testing.T) {
	host, remote, _, _, ok := RemoteTransport("sshpass -p 'hunter2' ssh prod-web 'df -h'")
	if !ok {
		t.Fatal("not parsed as a transport")
	}
	action, resources, _ := AuthorizeRemote(host, remote)
	if action != ActionShellRemoteRead {
		t.Errorf("action = %q, want %q — df on a declared host stays quiet", action, ActionShellRemoteRead)
	}
	want := RemoteResource("prod-web", "df -h")
	if len(resources) != 1 || resources[0] != want {
		t.Fatalf("resources = %v, want [%q]", resources, want)
	}
	if strings.Contains(resources[0], "hunter2") {
		t.Errorf("the secret reached the stored resource: %q", resources[0])
	}

	// The same line with a writing payload asks under the write action.
	host, remote, _, _, ok = RemoteTransport("ssh prod-web 'systemctl restart nginx'")
	if !ok {
		t.Fatal("not parsed as a transport")
	}
	action, _, _ = AuthorizeRemote(host, remote)
	if action != ActionShellRemote {
		t.Errorf("action = %q, want %q", action, ActionShellRemote)
	}
}

// The login a line asks for travels with it, because the caller that runs the line
// on another machine's behalf has to know when the model asked for somebody else:
// taking over `deploy@prod` and running it as the saved root is work under an
// identity nobody approved.
func TestRemoteTransportReadsTheLogin(t *testing.T) {
	cases := []struct {
		line     string
		wantUser string
	}{
		{"ssh root@203.0.113.10 uptime", "root"},
		{"ssh deploy@203.0.113.10 uptime", "deploy"},
		{"ssh -l deploy 203.0.113.10 uptime", "deploy"},
		{"ssh -o User=deploy 203.0.113.10 uptime", "deploy"},
		{`ssh -oUser=deploy 203.0.113.10 "df -h"`, "deploy"},
		{`ssh -o HostName=203.0.113.10 -o User=deploy "df -h"`, "deploy"},
		// The option is ssh's own word for the login and outranks the slot.
		{"ssh -o User=deploy root@203.0.113.10 uptime", "deploy"},
		{"ssh 203.0.113.10 uptime", ""},
		{"scp deploy@203.0.113.10:/a ./b", "deploy"},
		{"rsync -az ./build deploy@203.0.113.10:/srv/", "deploy"},
	}
	for _, c := range cases {
		_, _, _, user, ok := RemoteTransport(c.line)
		if !ok {
			t.Errorf("%q: not a transport", c.line)
			continue
		}
		if user != c.wantUser {
			t.Errorf("%q: user = %q, want %q", c.line, user, c.wantUser)
		}
	}
}
