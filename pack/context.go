package pack

import (
	"context"
	"fmt"
)

// cancelChunk 是数值循环每次检查 context 的步长（按块检查，不在内层逐值轮询）。
const cancelChunk = 32768

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// contextErr 用 %w 包装 ctx.Err()，使 errors.Is 对 context.Canceled /
// context.DeadlineExceeded 成立。未取消时返回 nil。
func contextErr(ctx context.Context) error {
	if err := nonNilContext(ctx).Err(); err != nil {
		return fmt.Errorf("pack: decoding canceled: %w", err)
	}
	return nil
}
