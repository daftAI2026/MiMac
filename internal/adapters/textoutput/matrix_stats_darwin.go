//go:build !mimac_direct_matrix

// [INPUT] 普通构建下的投递检查
// [OUTPUT] 无注入的原生路径
// [POS] 普通构建中的空测试钩子。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

func matrixAXEvent(int, int) {}

func matrixCaptureFault(*nativeAPI) {}

func matrixBoardRead() {}

func matrixMarkerFault(*nativeAPI) {}

func matrixPasteFault(*nativeAPI) {}

func matrixFinalCheck(check func() bool) func() bool { return check }

func matrixClickAPI(base *nativeAPI) *nativeAPI { return base }
