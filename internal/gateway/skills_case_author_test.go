package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSkillMutationCaseAuthorRejectsAliasesBeforeOptimisticAndLifecycleFieldsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_registry"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["skill_management"] = true })
	if e := db.EnsureDeclaredTeams(context.Background(), s.config.Load().Keys); e != nil {
		t.Fatal(e)
	}
	csrf := strings.Split(cookie, ".")[1]
	cases := []struct{ method, alias string }{
		{"PUT", "Version"}, {"PUT", "Base_Fingerprint"}, {"PUT", "Skill"},
		{"POST", "Version"}, {"POST", "Base_Fingerprint"}, {"POST", "Revision"},
		{"DELETE", "Version"}, {"DELETE", "Base_Fingerprint"}, {"DELETE", "Mode"},
	}
	for i, c := range cases {
		t.Run(c.method+"/"+c.alias, func(t *testing.T) {
			p := gatewaySkillFixture()
			p.ID = fmt.Sprintf("case-author-%d", i)
			fp := ""
			endpoint := "/api/v1/admin/skills/" + p.ID
			if c.method != "PUT" {
				p.Published = true
				editLiveConfig(s, func(cfg *liveConfig) { cfg.Skills = append(s.config.Load().Skills, p) })
				fp, _ = config.SkillFingerprint(p)
			}
			body := ""
			switch c.method {
			case "PUT":
				raw, _ := json.Marshal(p)
				body = fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"skill":%s}`, fp, raw)
			case "POST":
				body = fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"revision":0}`, fp)
				endpoint += "/publish"
			case "DELETE":
				body = fmt.Sprintf(`{"version":0,"base_fingerprint":%q,"mode":"disable"}`, fp)
			}
			switch c.alias {
			case "Version":
				body = strings.Replace(body, `"version":0`, `"version":999,"Version":0`, 1)
			case "Base_Fingerprint":
				body = strings.Replace(body, `"base_fingerprint":`+fmt.Sprintf("%q", fp), `"base_fingerprint":"unreviewed"`, 1)
				body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"Base_Fingerprint":%q}`, fp)
			case "Skill":
				raw, _ := json.Marshal(p)
				body = strings.TrimSuffix(body, "}") + `,"Skill":` + string(raw) + `}`
			case "Revision":
				body = strings.Replace(body, `"revision":0`, `"revision":101,"Revision":0`, 1)
			case "Mode":
				body = strings.Replace(body, `"mode":"disable"`, `"mode":"disable","Mode":"revert"`, 1)
			}
			if got := adminProviderRequest(s, c.method, endpoint, cookie, csrf, body); got.Code != 400 {
				t.Fatalf("case alias bypassed wire contract: HTTP %d %s", got.Code, got.Body.String())
			}
		})
	}
}
