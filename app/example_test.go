package app_test

import (
	"context"
	"fmt"

	"github.com/zhuud/boot/app"
)

// ExampleApp_Run 演示一次完整运行：启动 Server，AfterStart 后请求停止，按阶段清理。
func ExampleApp_Run() {
	var application *app.App
	worker := app.ServerFuncs{
		Name: "worker",
		StartFunc: func(ctx context.Context) error {
			<-ctx.Done() // 停止流程进入 Server 阶段时取消。
			return nil
		},
		StopFunc: func(context.Context) error {
			fmt.Println("stop worker")
			return nil
		},
	}
	application = app.New(
		app.WithName("orders"),
		app.WithSignals(), // 示例不监听系统信号。
		app.WithServers(worker),
		app.WithAfterStart(func(ctx context.Context) error {
			info, _ := app.FromContext(ctx)
			fmt.Println("started", info.Name)
			application.Stop()
			return nil
		}),
		app.WithBeforeStop(func(context.Context) error {
			fmt.Println("deregister")
			return nil
		}),
		app.WithAfterStop(func(context.Context) error {
			fmt.Println("stopped")
			return nil
		}),
	)
	if err := application.Run(context.Background()); err != nil {
		fmt.Println("run:", err)
	}
	// Output:
	// started orders
	// deregister
	// stop worker
	// stopped
}
