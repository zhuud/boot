# boot

本库是 Go 规范的实现示例。编写或修改本库时：

1. 先读 [`/Users/zhuud/Code/rule/rules/style-go.mdc`](/Users/zhuud/Code/rule/rules/style-go.mdc)，没有则读[远程版本](https://github.com/zhuud/rule/blob/master/rules/style-go.mdc)，再读相邻包的现有写法。
2. 行为变化整体重新梳理，补或者删除测试；热路径补 benchmark。
3. 提交前：`gofmt -s -w . && go vet ./... && go test ./... && go test -race ./...`
