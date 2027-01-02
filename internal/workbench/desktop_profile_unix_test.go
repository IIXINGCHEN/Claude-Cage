//go:build !windows

package workbench

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
)

const migrationID = "0123456789abcdef01234567"

// Run the embedded launcher up to systemd-run with a private account home.
// The new service must see the complete profile before it starts.
func profileLauncher(helper string) string {
	script := strings.NewReplacer("test -x /usr/bin/claude-desktop", ":",
		". /usr/local/lib/desktop-start.sh", `desktop_start() {
  touch "$base/started"
  if [[ $action == start ]]; then
    HOME="$base/home" XDG_RUNTIME_DIR="$base" /bin/bash "$program" --apps notify "$base" default legacy start
  fi
}
desktop_follow() { wait "$1"; }`,
		"/usr/local/bin/client_runtime.py", "/nonexistent-runtime",
		"/usr/local/lib/desktop-profile.py", helper,
		"/usr/bin/python3 -I /usr/local/lib/desktop-identity.py", "true",
		" claude-desktop ${gpu_args", " true ${gpu_args").Replace(linuxAccountDesktop)
	return `flock() { :; }
systemctl() { if [[ $1 == show ]]; then echo "${STATE:-inactive}"; else return 3; fi; }
sudo() { :; }
` + script
}

func launchProfile(t *testing.T, home, action string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-c", profileLauncher("../cage/desktop-profile.py"), "--", migrationID, "default", "shared", "persistent", action)
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func putProfileFile(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkProfileFile(t *testing.T, path, value string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != value {
		t.Fatalf("%s: got %q, %v, want %q", path, b, err, value)
	}
}

func TestDesktopProfileUpgrade(t *testing.T) {
	for _, kind := range []string{"missing", "empty", "settings", "cache"} {
		t.Run(kind, func(t *testing.T) {
			home := newLocalGuest(t).home
			base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
			old, current := base+"/data", base+"/home/.config/Claude"
			putProfileFile(t, old+"/Cookies", "old")
			putProfileFile(t, old+"/Local Storage/leveldb/CURRENT", "state")
			putProfileFile(t, base+"/home/.local/share/keyrings/login.keyring", "unchanged")
			if kind != "missing" {
				if err := os.MkdirAll(current, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "cache" {
				putProfileFile(t, current+"/logs/main.log", "log")
				putProfileFile(t, current+"/GPUCache/index", "cache")
			}
			if kind == "settings" {
				putProfileFile(t, current+"/os-entry-points.json", "{}")
				putProfileFile(t, current+"/claude_desktop_config.json", `{"preferences":{"theme":"dark"}}`)
			}
			for i := 0; i < 2; i++ {
				if out, err := launchProfile(t, home, "start"); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				checkProfileFile(t, current+"/Cookies", "old")
				checkProfileFile(t, current+"/Local Storage/leveldb/CURRENT", "state")
				checkProfileFile(t, base+"/home/.local/share/keyrings/login.keyring", "unchanged")
				if kind == "settings" {
					checkProfileFile(t, current+"/os-entry-points.json", "{}")
					checkProfileFile(t, current+"/claude_desktop_config.json", `{"preferences":{"theme":"dark"}}`)
				}
				if found, _ := filepath.Glob(base + "/desktop-archives/*/profile"); len(found) != 0 {
					t.Fatal("unneeded second profile after automatic migration")
				}
				if _, err := os.Stat(old); !os.IsNotExist(err) {
					t.Fatal("old path still active")
				}
			}
		})
	}
}

func TestDesktopProfileInterruptedAndRolledBack(t *testing.T) {
	home := newLocalGuest(t).home
	base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
	old, current := base+"/data", base+"/home/.config/Claude"
	// A crash after archiving the destination leaves the source and archive intact.
	saved := base + "/desktop-archives/current-123/profile/Cookies"
	putProfileFile(t, saved, "saved")
	putProfileFile(t, old+"/Cookies", "first")
	if out, err := launchProfile(t, home, "browser"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	checkProfileFile(t, old+"/Cookies", "first")
	if out, err := launchProfile(t, home, "start"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	checkProfileFile(t, current+"/Cookies", "first")
	checkProfileFile(t, saved, "saved")
	// Opening the old browser can recreate a settings-only data directory.
	putProfileFile(t, old+"/claude_desktop_config.json", "{}")
	if out, err := launchProfile(t, home, "start"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	checkProfileFile(t, current+"/Cookies", "first")
	checkProfileFile(t, saved, "saved")
}

func TestDesktopProfileMigrationFailureStopsLaunch(t *testing.T) {
	home := newLocalGuest(t).home
	base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
	putProfileFile(t, base+"/data/Cookies", "private")
	putProfileFile(t, base+"/home/.config/Claude/os-entry-points.json", "{}")
	cmd := exec.Command("/bin/bash", "-c", profileLauncher("../cage/desktop-profile.py"), "--", migrationID, "default", "shared", "persistent", "start")
	cmd.Env = []string{"HOME=" + home, "STATE=deactivating", "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "desktop-profile-busy") {
		t.Fatalf("moved files while service was stopping: %v %s", err, out)
	}
	checkProfileFile(t, base+"/data/Cookies", "private")
	if err := os.Symlink(home, base+"/desktop-archives"); err != nil {
		t.Fatal(err)
	}
	out, err := launchProfile(t, home, "start")
	if err == nil || !strings.Contains(out, "desktop-profile-unavailable") {
		t.Fatalf("failed migration should stop launch: %v, %s", err, out)
	}
	if _, err := os.Stat(base + "/started"); !os.IsNotExist(err) {
		t.Fatal("started without migrated data")
	}
	checkProfileFile(t, base+"/data/Cookies", "private")
	checkProfileFile(t, base+"/home/.config/Claude/os-entry-points.json", "{}")
}

// Construct only the metadata available before Desktop starts. No cookie value
// is needed to choose a profile, and unrelated long-lived cookies are common.
func putDesktopCookies(t *testing.T, folder, state string) {
	t.Helper()
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-I", "-c", `import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as db:
    db.execute("CREATE TABLE cookies(host_key TEXT, name TEXT, has_expires INTEGER, expires_utc INTEGER)")
    past, future = 13222310400000000, 16725225600000000
    state = sys.argv[2]
    if state != "expired":
        db.execute("INSERT INTO cookies VALUES('.claude.ai','theme',1,?)", (future,))
        db.execute("INSERT INTO cookies VALUES('.example.test','sessionKey',1,?)", (future,))
    db.execute("INSERT INTO cookies VALUES('.claude.ai','sessionKey',1,?)",
               (future if state == "live" else past,))`, folder+"/Cookies", state)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
}

func TestDesktopProfileAutomaticStart(t *testing.T) {
	for _, tc := range []struct{ name, old, current, want string }{
		{"only old login looks usable", "live", "stale", "legacy"},
		{"only current login looks usable", "stale", "live", "current"},
		{"both look usable", "live", "live", "current"},
		{"both expired", "expired", "expired", "current"},
		{"neither known", "", "", "current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := newLocalGuest(t).home
			base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
			old, current := base+"/data", base+"/home/.config/Claude"
			putProfileFile(t, old+"/Local Storage/marker", "legacy")
			putProfileFile(t, current+"/Local Storage/marker", "current")
			if tc.old != "" {
				putDesktopCookies(t, old+"/Network", tc.old)
				putDesktopCookies(t, current, tc.current)
			}
			const config = "/claude_desktop_config.json"
			putProfileFile(t, old+config, `{"preferences":{"theme":"dark","legacy":true},"mcpServers":{"old":{}}}`)
			putProfileFile(t, current+config, `{"preferences":{"theme":"light","current":true},"mcpServers":{"new":{}}}`)
			s := testServer(t)
			if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{}, PendingDesktop: migrationID}); err != nil {
				t.Fatal(err)
			}
			mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
				// Install just the two helpers from the actual SSH input in the test home.
				if strings.Contains(command, "systemd-run --quiet --pipe") {
					return `awk '
                        /^sudo tee .*\/desktop-(profile|history)\.py / {file=$3; sub(/^.*\//,"",file); next}
                        /^DESKTOP_(PROFILE|HISTORY)$/ {file=""; next}
                        file!="" {print > file}
                    '`
				}
				if strings.Contains(command, shellescape.Quote(linuxAccountDesktop)) {
					return strings.Replace(command, shellescape.Quote(linuxAccountDesktop), shellescape.Quote(profileLauncher("./desktop-profile.py")), 1)
				}
				return "exit 1"
			})
			for i := 0; i < 2; i++ {
				r := request(s, "POST", "/api/desktop-instances/"+migrationID+"/start", s.origin, "{}", true)
				if r.Code != 200 {
					t.Fatalf("start: %d %s", r.Code, r.Body.String())
				}
				if job := awaitJobIdle(t, &s.jobs); job.Error != "" || job.Canceled || job.Recovery != "" {
					t.Fatalf("ordinary start should open Desktop without user input: %+v", job)
				}
				checkProfileFile(t, current+"/Local Storage/marker", tc.want)
				checkProfileFile(t, base+"/started", "")
			}
			var merged struct {
				Preferences map[string]any
				MCPServers  map[string]any
			}
			data, err := os.ReadFile(current + config)
			theme, server := "dark", "old"
			if tc.want == "current" {
				theme, server = "light", "new"
			}
			if err != nil || json.Unmarshal(data, &merged) != nil || merged.Preferences["theme"] != theme ||
				merged.Preferences["legacy"] != true || merged.Preferences["current"] != true ||
				len(merged.MCPServers) != 1 || merged.MCPServers[server] == nil {
				t.Fatalf("preference merge changed selected profile or tools: %s %v", data, err)
			}
			archives, err := filepath.Glob(base + "/desktop-archives/*/profile/Local Storage/marker")
			if err != nil || len(archives) != 1 {
				t.Fatalf("missing or repeated backup: %v %v", archives, err)
			}
			other := "legacy"
			if tc.want == "legacy" {
				other = "current"
			}
			checkProfileFile(t, archives[0], other)
		})
	}
}

func TestDesktopProfileSettings(t *testing.T) {
	home := newLocalGuest(t).home
	base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
	old, current := base+"/data", base+"/home/.config/Claude"
	const name = "/claude_desktop_config.json"
	putProfileFile(t, old+"/Cookies", "legacy")
	putProfileFile(t, old+name, `{"preferences":{"theme":"dark"},"mcpServers":{"computer":{"command":"own"}}}`)
	const settings = `{"preferences":{"theme":"light","sidebarMode":"chat"},"mcpServers":{"computer":{"command":"other"}}}`
	putProfileFile(t, current+name, settings)
	if out, err := launchProfile(t, home, "start"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b, err := os.ReadFile(current + name)
	var result struct {
		Preferences map[string]string
		MCPServers  map[string]map[string]string
	}
	if err != nil || json.Unmarshal(b, &result) != nil || result.Preferences["theme"] != "dark" || result.Preferences["sidebarMode"] != "chat" || result.MCPServers["computer"]["command"] != "own" {
		t.Fatalf("lost or overwritten Desktop settings: %v %s", err, b)
	}
	archived, err := filepath.Glob(base + "/desktop-archives/*/profile" + name)
	if err != nil || len(archived) != 1 {
		t.Fatalf("missing settings backup: %v %v", archived, err)
	}
	checkProfileFile(t, archived[0], settings)
}

func TestDesktopProfileJoinsOnlyUsableCodeSessions(t *testing.T) {
	const owner = "11111111-1111-1111-1111-111111111111"
	const org = "22222222-2222-2222-2222-222222222222"
	const before = "33333333-3333-3333-3333-333333333333"
	const after = "44444444-4444-4444-4444-444444444444"
	const deleted = "55555555-5555-5555-5555-555555555555"
	const foreign = "66666666-6666-6666-6666-666666666666"
	const missing = "77777777-7777-7777-7777-777777777777"
	for _, choice := range []string{"legacy", "current", "expired"} {
		t.Run(choice, func(t *testing.T) {
			home := newLocalGuest(t).home
			base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
			old, current := base+"/data", base+"/home/.config/Claude"
			active, other := current, old
			if choice == "legacy" {
				active, other = old, current
			}
			const index = "/claude-code-sessions/" + owner + "/" + org + "/"
			for id, folder := range map[string]string{before: other, after: active, deleted: other, foreign: other, missing: other} {
				dir := folder + index
				if id == foreign {
					dir = strings.Replace(dir, org, foreign, 1)
				}
				putProfileFile(t, dir+"local_"+id+".json", `{"cliSessionId":"`+id+`","sessionId":"local_`+id+`","cwd":"/work","title":"test","permissionMode":"bypassPermissions"}`)
				if id != missing {
					putProfileFile(t, base+"/code/projects/-work/"+id+".jsonl", `{"text":"body-`+id+`"}`)
				}
			}
			putProfileFile(t, active+index+"deleted_"+deleted, "")
			putProfileFile(t, active+"/Local Storage/marker", "keep")
			putDesktopCookies(t, active, "live")
			putProfileFile(t, other+"/Cache/cache-entry", "discard")
			if choice == "expired" {
				putDesktopCookies(t, other, "expired")
			} else {
				putDesktopCookies(t, other, "stale")
			}
			if out, err := launchProfile(t, home, "start"); err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			checkProfileFile(t, current+"/Local Storage/marker", "keep")
			for _, id := range []string{before, after} {
				raw, err := os.ReadFile(current + index + "local_" + id + ".json")
				var row map[string]any
				if err != nil || json.Unmarshal(raw, &row) != nil || row["cliSessionId"] != id || (id == before && row["permissionMode"] != nil) {
					t.Fatalf("unusable Code session %s: %s %v", id, raw, err)
				}
				checkProfileFile(t, base+"/code/projects/-work/"+row["cliSessionId"].(string)+".jsonl", `{"text":"body-`+id+`"}`)
			}
			if found, _ := filepath.Glob(current + "/claude-code-sessions/*/*/local_*.json"); len(found) != 2 {
				t.Fatalf("unexpected Code sessions %v", found)
			}
			if found, _ := filepath.Glob(base + "/desktop-archives/*/profile/Cache"); len(found) != 0 {
				t.Fatal("retained inactive cache")
			}
			if found, _ := filepath.Glob(base + "/desktop-archives/*/profile/Cookies"); choice == "expired" && len(found) != 0 {
				t.Fatal("retained expired login")
			}
		})
	}
}

func TestDesktopProfileBoundAccountWithoutNewCodeList(t *testing.T) {
	home := newLocalGuest(t).home
	base := filepath.Join(home, ".local/share/desktop-profiles", migrationID)
	config := filepath.Join(home, ".local/share/workbench/claude-accounts", migrationID, "config")
	const user = "11111111-1111-1111-1111-111111111111"
	const org = "22222222-2222-2222-2222-222222222222"
	const sid = "33333333-3333-3333-3333-333333333333"
	const entry = "/claude-code-sessions/" + user + "/" + org + "/local_" + sid + ".json"
	const body = `{"sessionId": "local_` + sid + `", "cliSessionId": "` + sid + `", "cwd": "/work"}`
	putProfileFile(t, config+"/.claude.json", `{"oauthAccount":{"accountUuid":"`+user+`","organizationUuid":"`+org+`"}}`)
	putProfileFile(t, config+"/projects/-work/"+sid+".jsonl", "original conversation")
	putProfileFile(t, base+"/data"+entry, body)
	putProfileFile(t, base+"/data/claude_desktop_config.json", `{"preferences":{"theme":"dark"}}`)
	putProfileFile(t, base+"/home/.config/Claude/claude_desktop_config.json", `{"preferences":{"layout":"wide"}}`)
	putProfileFile(t, base+"/home/.config/Claude/Cookies", "current")
	cmd := exec.Command("/bin/bash", "-c", profileLauncher("../cage/desktop-profile.py"), "--", migrationID, migrationID, "shared", "persistent", "start")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	var row map[string]any
	raw, err := os.ReadFile(base + "/home/.config/Claude" + entry)
	if err != nil || json.Unmarshal(raw, &row) != nil || row["cliSessionId"] != sid {
		t.Fatalf("missing account session: %v %s", err, raw)
	}
	checkProfileFile(t, config+"/projects/-work/"+sid+".jsonl", "original conversation")
	if found, _ := filepath.Glob(base + "/desktop-archives/*/profile"); len(found) != 0 {
		t.Fatal("retained already merged sessions and settings")
	}
}
