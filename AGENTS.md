# boot

本库是 Go 规范的实现示例。编写或修改本库时：

1. 先读 [`rule/go-code-style.md`](/Users/zhuud/Code/rule/go-code-style.md) 本地没有再读 [Go 代码规范](https://github.com/zhuud/rule/blob/master/go-code-style.md)，再读相邻包的现有写法。
2. 行为变化整体重新梳理，补或者删除测试；热路径补 benchmark。
3. 提交前：`gofmt -s -w . && go vet ./... && go test ./... && go test -race ./...`
