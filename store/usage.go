package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"path/filepath"
	"runtime"
	"text/tabwriter"
	"time"

	"github.com/Rivermooter/Warden/provider"
)

type metered struct {
	provider.Provider
	st                   *Store
	purpose, name, model string
}

func (s *Store) Meter(p provider.Provider, purpose, name, model string) provider.Provider {
	return &metered{p, s, purpose, name, model}
}

func (m *metered) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	start := time.Now()
	resp, err := m.Provider.Complete(ctx, req)
	if dbErr := m.record(start, time.Since(start), resp.Usage, err != nil); dbErr != nil {
		// 统计失败不能重试一次本来已经成功且可能计费的调用。
		slog.Warn("用量记录失败", "err", dbErr)
	}
	return resp, err
}

func (m *metered) record(start time.Time, elapsed time.Duration, u provider.Usage, failed bool) error {
	_, err := m.st.db.Exec(`INSERT INTO daily_usage(day,purpose,provider,model,calls,failed,input,output,elapsed_ms,unreported)
 VALUES(?,?,?,?,1,?,?,?,?,?) ON CONFLICT(day,purpose,provider,model) DO UPDATE SET
 calls=calls+1,failed=failed+excluded.failed,input=input+excluded.input,output=output+excluded.output,
 elapsed_ms=elapsed_ms+excluded.elapsed_ms,unreported=unreported+excluded.unreported`,
		start.UTC().Format(time.DateOnly), m.purpose, m.name, m.model, boolInt(failed), u.InputTokens, u.OutputTokens, elapsed.Milliseconds(), boolInt(u.InputTokens == 0 && u.OutputTokens == 0))
	return err
}

func UsageReport(path string, days int, w io.Writer) error {
	if days < 1 || days > 3660 {
		return fmt.Errorf("usage-days 必须在 1 到 3660 之间")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	abs = filepath.ToSlash(abs)
	if runtime.GOOS == "windows" {
		abs = "/" + abs
	}
	uri := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	since := time.Now().UTC().AddDate(0, 0, 1-days).Format(time.DateOnly)
	rows, err := db.Query(`SELECT day,purpose,provider,model,calls,failed,input,output,elapsed_ms/calls,unreported
 FROM daily_usage WHERE day>=? ORDER BY day DESC,purpose,provider,model`, since)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(out, "UTC\tPURPOSE\tPROVIDER\tMODEL\tCALLS\tFAILED\tINPUT\tOUTPUT\tAVG_MS\tNO_USAGE")
	for rows.Next() {
		var day, purpose, name, model string
		var calls, failed, in, output, avg, missing int64
		if err := rows.Scan(&day, &purpose, &name, &model, &calls, &failed, &in, &output, &avg, &missing); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n", day, purpose, name, model, calls, failed, in, output, avg, missing)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return out.Flush()
}
