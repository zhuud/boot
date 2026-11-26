package app

import (
	"github.com/spf13/cobra"
)

// CommandConfig 描述 root 命令。root 本身不启动任何 Server。
//
// 进程模型（serve / consume / cron）和业务配置属于产品；boot 只提供命令骨架，
// 以及常驻进程的 [RunE]。配置在叶子命令里按需加载，help / completion 不会触碰。
// Name 和 Version 同时作为 [RunE] 创建的 App 的默认应用名和版本。
type CommandConfig struct {
	Name        string
	Version     string
	Description string
	Commands    []*cobra.Command
}

// NewCommand 创建 root 并挂载子命令；nil 子命令被忽略。
// 一次性命令写普通 RunE；常驻实例用 [RunE]。
func NewCommand(config CommandConfig) *cobra.Command {
	root := &cobra.Command{
		Use:           config.Name,
		Short:         config.Description,
		Version:       config.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	for _, command := range config.Commands {
		if command != nil {
			root.AddCommand(command)
		}
	}
	// 提前注册布尔标志，避免 Cobra Find 把 --help 后的配置标志当成它的值。
	root.InitDefaultHelpFlag()
	return root
}

// RunE 把叶子命令适配为 cobra RunE：构造 Option → [New] → [App.Run]。
// root 命令名和 Version 作为默认的 [WithName]、[WithVersion]，build 返回的 Option 可以覆盖。
// command.Context() 显式传给 Run；错误原样返回，退出码由 main 决定。
func RunE(build func(*cobra.Command, []string) ([]Option, error)) func(*cobra.Command, []string) error {
	return func(command *cobra.Command, args []string) error {
		options, err := build(command, args)
		if err != nil {
			return err
		}
		root := command.Root()
		var defaults []Option
		if name := root.Name(); name != "" {
			defaults = append(defaults, WithName(name))
		}
		defaults = append(defaults, WithVersion(root.Version))
		return New(append(defaults, options...)...).Run(command.Context())
	}
}
