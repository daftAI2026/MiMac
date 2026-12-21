//go:build !darwin

package keyboard

import (
	"context"
	"time"
)

func readNativeInventory(ctx context.Context) (Inventory, error) {
	if err := ctx.Err(); err != nil {
		return Inventory{}, err
	}
	return Inventory{ReadAt: time.Now()}, nil
}
