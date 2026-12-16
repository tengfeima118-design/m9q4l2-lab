// Command server 是网关服务入口（Android APK 也用它：libhub.so）。
// 启动前把工作目录切到可执行文件所在目录（Android 上 /system/bin 之类不可写，
// 所以下面用 -config 的目录作为数据根）。
package main

import (
	"os"
	"path/filepath"

	"github.com/linguo2625469/workbuddy2api-panel/internal/appserver"
)

func main() {
	// Android：可执行文件在 APK 的 nativeLibraryDir 里，目录不可写；
	// 由壳通过 -config <私有目录>/config.json 指定数据根，这里把 cwd 切到该目录，
	// 让 ./auths、./data/*.json 等相对路径都落在 App 私有目录。
	for i, a := range os.Args {
		if a == "-config" && i+1 < len(os.Args) {
			if dir := filepath.Dir(os.Args[i+1]); dir != "" && dir != "." {
				_ = os.MkdirAll(dir, 0o755)
				_ = os.Chdir(dir)
			}
			break
		}
	}
	appserver.Run()
}
