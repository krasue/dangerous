// Command dangerous-vapid 生成 / 查看 Web Push 用的 VAPID 密钥对。
//
// 为什么单独做成命令：私钥是「可冒充本站向任何已订阅设备推送」的凭据，
// 只能由部署者在服务器上生成一次、直接写进 server.env（600），
// 绝不经过仓库、快照、聊天记录或工单。
//
// 用法：
//   dangerous-vapid                 # 只在终端打印（用于手工粘贴）
//   dangerous-vapid -env            # 输出三行 KEY=VALUE，便于 >> server.env
//   dangerous-vapid -subject https://dangerous.example.com -env
//
// 生成后把 DANGEROUS_VAPID_* 放进 server.env 并重启服务；healthz 日志里
// 会出现 web_push=true。换密钥会让所有已订阅设备失效（推送服务按旧公钥
// 签的 JWT 会被拒），用户需要重新打开一次 App 让前端重新订阅。
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/qclaw/dangerous/internal/push"
)

func main() {
	asEnv := flag.Bool("env", false, "输出可直接追加到 server.env 的 KEY=VALUE 三行")
	// sub 声明随部署域名走：优先 -subject，其次部署机 server.env 里的 DANGEROUS_VAPID_SUBJECT，
	// 都没有时用 RFC 2606 保留域名占位（绝不在源码里写死任何真实部署域名）。
	subject := flag.String("subject", "",
		"VAPID 的 sub 声明：推送服务出问题时联系谁（mailto: 或 https:）；默认读 DANGEROUS_VAPID_SUBJECT")
	flag.Parse()

	sub := strings.TrimSpace(*subject)
	if sub == "" {
		sub = strings.TrimSpace(os.Getenv("DANGEROUS_VAPID_SUBJECT"))
	}
	if sub == "" {
		sub = "mailto:admin@invalid"
	}

	pub, priv, err := push.GenerateVAPID()
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成 VAPID 密钥失败：", err)
		os.Exit(1)
	}

	if *asEnv {
		fmt.Printf("DANGEROUS_VAPID_PUBLIC_KEY=%s\n", pub)
		fmt.Printf("DANGEROUS_VAPID_PRIVATE_KEY=%s\n", priv)
		fmt.Printf("DANGEROUS_VAPID_SUBJECT=%s\n", sub)
		return
	}

	fmt.Println("VAPID 公钥（会下发给浏览器，可公开）：")
	fmt.Println(pub)
	fmt.Println()
	fmt.Println("VAPID 私钥（等同于推送签名凭据，只写进 server.env）：")
	fmt.Println(priv)
	fmt.Println()
	fmt.Printf("DANGEROUS_VAPID_SUBJECT=%s\n", sub)
}
