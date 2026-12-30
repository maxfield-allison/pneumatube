package catalogue_test

import (
	"fmt"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func BenchmarkSearchRoutes400(b *testing.B) {
	id := map[string]any{"type": "string"}
	tools := []upstream.Tool{
		readTool("get_alpha", "", obj(map[string]any{"alpha_id": id}, "alpha_id"), obj(map[string]any{"beta_id": id})),
		readTool("get_beta", "", obj(map[string]any{"beta_id": id}, "beta_id"), obj(map[string]any{"gamma_id": id})),
		readTool("get_gamma", "", obj(map[string]any{"gamma_id": id}, "gamma_id"), nil),
	}
	for i := len(tools); i < 400; i++ {
		tools = append(tools, readTool(fmt.Sprintf("get_record_%03d", i), "Read inventory record.", obj(map[string]any{"id": id}, "id"), obj(map[string]any{"record_id": id})))
	}
	c := catalogue.Build("demo", tools).WithSearchRoutes()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.Search("alpha gamma", 10, catalogue.TypeScript).Text()
	}
}
