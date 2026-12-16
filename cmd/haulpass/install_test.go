package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/snskArora/haulpass/internal/transport"
)

// shellServer is an SSH server that runs each command with sh in home, as a login on a real target would.
func shellServer(t *testing.T, home string) (*transport.SSH, ssh.PublicKey) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) == "pw" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot listen on localhost:", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range creqs {
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							var p struct{ Command string }
							ssh.Unmarshal(req.Payload, &p)
							req.Reply(true, nil)
							go func() {
								c := exec.Command("sh", "-c", p.Command)
								c.Dir, c.Stdout, c.Stderr = home, ch, ch.Stderr()
								in, _ := c.StdinPipe()
								go func() { io.Copy(in, ch); in.Close() }()
								code := 0
								if err := c.Run(); err != nil {
									code = 1
								}
								ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
								ch.Close()
							}()
						}
					}()
				}
			}()
		}
	}()
	return &transport.SSH{Addr: ln.Addr().String(), User: "u", HostKey: ssh.FixedHostKey(signer.PublicKey()),
		Auth: transport.PasswordAuth(func() (string, error) { return "pw", nil })}, signer.PublicKey()
}

func TestAgentInstallUpgradeAndRefusal(t *testing.T) {
	home := t.TempDir()
	d, _ := shellServer(t, home)
	sh, err := d.Shell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sh.Close()
	dest := ".local/bin/haulpass"
	v1 := []byte("#!/bin/sh\necho haulpass version 1\n")
	v2 := []byte("#!/bin/sh\necho haulpass version 2\n")

	status, err := installAgent(sh, v1, dest, false)
	if err != nil || !strings.HasPrefix(status, "installed") || !strings.Contains(status, "version 1") {
		t.Fatal(status, err)
	}
	fi, err := os.Stat(filepath.Join(home, dest))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("not installed as an executable: %v %v", fi, err)
	}
	if status, err = installAgent(sh, v1, dest, false); err != nil || status != "already up to date" {
		t.Fatal(status, err)
	}
	if status, err = installAgent(sh, v2, dest, false); err != nil || !strings.HasPrefix(status, "upgraded") || !strings.Contains(status, "version 2") {
		t.Fatal(status, err)
	}
	// a binary that cannot run on the target must not replace the working one
	if _, err = installAgent(sh, []byte("#!/bin/sh\nexit 3\n"), dest, false); err == nil || !strings.Contains(err.Error(), "nothing was replaced") {
		t.Fatal("a broken binary was accepted:", err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, dest)); string(b) != string(v2) {
		t.Fatal("the working agent was replaced by a broken one")
	}
	if ents, _ := os.ReadDir(filepath.Join(home, ".local", "bin")); len(ents) != 1 {
		t.Fatalf("leftovers beside the agent: %v", ents)
	}
}

func TestPlatformCheck(t *testing.T) {
	if err := samePlatform("Plan9 mips\n"); err == nil || !strings.Contains(err.Error(), "--binary") {
		t.Fatal("a foreign platform was accepted:", err)
	}
	out, err := exec.Command("uname", "-sm").Output()
	if err != nil {
		t.Skip("no uname here")
	}
	if err := samePlatform(string(out)); err != nil {
		t.Fatal("this machine does not match itself:", err)
	}
}
