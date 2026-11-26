package config_test

import (
	"context"
	"fmt"

	"github.com/zhuud/boot/config"
	"github.com/zhuud/boot/config/env"
)

type exampleSource struct{}

func (s exampleSource) Load(ctx context.Context) ([]*config.KeyValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []*config.KeyValue{{Key: "example.json", Format: "json", Value: []byte(`{"server":{"port":"${PORT:8080}"}}`)}}, nil
}

func (s exampleSource) Watch(ctx context.Context) (config.Watcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return env.NewWatcher(), nil
}

func Example() {
	settings := config.New(config.WithSource(exampleSource{}), config.WithResolveActualTypes(true))
	defer func() {
		if err := settings.Close(); err != nil {
			fmt.Println(err)
		}
	}()
	if err := settings.Load(context.Background()); err != nil {
		fmt.Println(err)
		return
	}
	port, err := config.Read[int](settings, "server.port")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(port)
	// Output: 8080
}
