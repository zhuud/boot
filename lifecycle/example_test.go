package lifecycle_test

import (
	"context"
	"fmt"

	"github.com/zhuud/boot/lifecycle"
)

func ExampleLifecycle_Cleanup() {
	manager := lifecycle.New(lifecycle.WithPhaseDelay(0))
	manager.Register(func(context.Context) error {
		fmt.Println("db")
		return nil
	})
	manager.Register(func(context.Context) error {
		fmt.Println("server")
		return nil
	}, lifecycle.Drain())
	if err := manager.Cleanup(context.Background()); err != nil {
		fmt.Println(err)
	}
	// Output:
	// server
	// db
}
