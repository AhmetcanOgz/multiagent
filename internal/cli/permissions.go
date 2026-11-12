package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ClaudePermissionArgs komut öneklerini Claude Code'un izin flag'lerine çevirir.
// --allowedTools değişken sayıda argüman aldığı için sonuç argüman listesinin sonuna eklenmelidir.
func ClaudePermissionArgs(allow, deny []string) []string {
	var args []string
	add := func(flag string, cmds []string) {
		if len(cmds) == 0 {
			return
		}
		args = append(args, flag)
		for _, c := range cmds {
			args = append(args, "Bash("+c+")", "Bash("+c+" *)")
		}
	}
	add("--disallowedTools", deny)
	add("--allowedTools", allow)
	return args
}

// AntigravitySettingsPath agy'nin kullanıcı ayar dosyası.
func AntigravitySettingsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// managedFile harness'ın agy ayarlarına kendi eklediği kuralları hatırladığı dosya (settings.json'ın yanında).
const managedFile = "multiagent-managed.json"

// SyncAntigravityPermissions agy ayar dosyasındaki command(...) kurallarını config'le eşitler:
// eksik kuralları ekler, daha önce config'den gelip artık config'de olmayanları siler.
// Harness'ın hiç yönetmediği kurallara ve diğer ayarlara dokunmaz.
func SyncAntigravityPermissions(path string, allow, deny []string) (added, removed int, err error) {
	settings := map[string]any{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, 0, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &settings); err != nil {
			return 0, 0, fmt.Errorf("%s: %w", path, err)
		}
	}
	managedPath := filepath.Join(filepath.Dir(path), managedFile)
	managed := map[string][]string{}
	if b, err := os.ReadFile(managedPath); err == nil {
		_ = json.Unmarshal(b, &managed)
	}

	perms, _ := settings["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	want := map[string][]string{}
	for key, cmds := range map[string][]string{"allow": allow, "deny": deny} {
		wanted := map[string]bool{}
		for _, c := range cmds {
			rule := "command(" + c + ")"
			wanted[rule] = true
			want[key] = append(want[key], rule)
		}
		stale := map[string]bool{}
		for _, r := range managed[key] {
			stale[r] = !wanted[r]
		}
		list, _ := perms[key].([]any)
		kept := make([]any, 0, len(list))
		have := map[string]bool{}
		for _, r := range list {
			if rs, _ := r.(string); stale[rs] {
				removed++
				continue
			} else {
				have[rs] = true
			}
			kept = append(kept, r)
		}
		for _, rule := range want[key] {
			if !have[rule] {
				kept = append(kept, rule)
				have[rule] = true
				added++
			}
		}
		if len(kept) > 0 {
			perms[key] = kept
		} else {
			delete(perms, key)
		}
	}

	if added+removed > 0 {
		settings["permissions"] = perms
		out, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return 0, 0, err
		}
		if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
			return 0, 0, err
		}
	}
	out, _ := json.MarshalIndent(want, "", "  ")
	return added, removed, os.WriteFile(managedPath, append(out, '\n'), 0o600)
}
