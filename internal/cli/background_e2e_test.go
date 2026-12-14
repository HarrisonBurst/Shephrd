package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"shephrd/internal/testkit"
	"strings"
	"testing"
)

func TestBackgroundSkill(t *testing.T) {
	for _, key := range []string{"extend", "replace"} {
		t.Run(key, func(t *testing.T) {
			env := testkit.NewEnv(t)
			builtin := env.OK("skill", "background")["text"].(string)
			if !strings.Contains(builtin, "original authorized objective") {
				t.Fatal(builtin)
			}
			env.OK("init", "--host", "workhorse")
			path := filepath.Join(env.Home, "extra.md")
			env.AppendConfig(fmt.Sprintf("[skills.background]\n%s = %q", key, path))
			env.Refused("invalid_config", "skill", "background")
			env.OK("inbox")
			for _, body := range []string{"  ", "\xff", "Extra guidance"} {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if body != "Extra guidance" {
					env.Refused("invalid_config", "skill", "background")
					continue
				}
				got := env.OK("skill", "background")["text"].(string)
				if key == "replace" && got != body || key == "extend" && (!strings.HasPrefix(got, builtin) || !strings.HasSuffix(got, body)) {
					t.Fatal(got)
				}
			}
		})
	}
	for _, setting := range []string{"extend=42", "bad='unknown'", "extend='relative'", "replace='/a'\nextend='/b'", "replace=''"} {
		t.Run(setting, func(t *testing.T) {
			env := testkit.NewEnv(t)
			env.OK("init", "--host", "workhorse")
			env.AppendConfig("[skills.background]\n" + setting)
			env.OK("inbox")
			env.Refused("invalid_config", "skill", "background")
		})
	}
}
