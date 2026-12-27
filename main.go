package main

import (
	"context"
	"flag"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/controller"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/third"
	"github.com/yunzck8s/KubeZhiwei/utils"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
	"k8s.io/client-go/kubernetes"
)

func main() {
	migrateLegacy := flag.Bool("migrate-legacy", false, "执行 PVC/本地存量数据一次性迁移到 PostgreSQL 后立即退出")
	requireLegacyDir := flag.Bool("require-legacy-dir", false, "与 --migrate-legacy 配合，要求存量数据目录必须存在")
	flag.Parse()

	if err := third.InitConfig(""); err != nil {
		logger.Fatal("配置初始化失败: %v", err)
	}

	if *migrateLegacy {
		migCtx, migCancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer migCancel()
		var kubeClient kubernetes.Interface
		if config.InClusterMode {
			service.K8s.Init()
			if cs, err := service.K8s.GetClient("TST-1"); err == nil {
				kubeClient = cs
			} else {
				logger.Warn("[Migration] 获取集群客户端失败，跳过 ConfigMap/Secret 源迁移: %v", err)
			}
		} else {
			logger.Info("[Migration] 非 InCluster 模式，尝试初始化 K8s 客户端（如存在）")
			func() {
				defer func() {
					if r := recover(); r != nil {
						logger.Warn("[Migration] 初始化 K8s 客户端失败（将仅迁移本地目录文件）: %v", r)
					}
				}()
				service.K8s.Init()
				if cs, err := service.K8s.GetClient("TST-1"); err == nil {
					kubeClient = cs
				}
			}()
		}
		if err := service.RunLegacyImportCLI(migCtx, third.GlobalConfig, kubeClient, *requireLegacyDir); err != nil {
			logger.Fatal("存量数据迁移失败: %v", err)
		}
		return
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	//初始化gin对象
	r := gin.Default()
	//初始化k8s client
	service.K8s.Init()

	//=============== HA 运行时初始化 ===============//
	clientSet, err := service.K8s.GetClient("TST-1")
	if err != nil {
		logger.Fatal("集群连接失败: %v", err)
	}
	config.ApplyHARBACDefaultsAndEnv(third.GlobalConfig)
	if third.GlobalConfig.HA.Enabled || third.GlobalConfig.Postgres.IsConfigured() || third.GlobalConfig.Redis.IsConfigured() {
		if _, err := service.InitHARuntime(appCtx, third.GlobalConfig, clientSet); err != nil {
			logger.Fatal("初始化 HA PostgreSQL/Valkey 运行时失败: %v", err)
		}
		service.StartHACacheSyncIfRegistered(appCtx)
	} else {
		log.Println("[HA] 未配置 PostgreSQL/Valkey 与 HA 开关，以单机兼容模式启动")
	}

	// 从配置文件初始化Dump配置
	config.InitDumpConfigFromYaml(&third.GlobalConfig.Dump)

	// 初始化MinIO服务
	if err := service.InitMinIOService(); err != nil {
		logger.Error("MinIO服务初始化失败: %v", err)
		log.Printf("[Warning] MinIO连接失败，dump上传功能将被禁用")
	}

	// 初始化OOM Dump服务
	service.InitOOMDumpService()

	// 初始化应用市场服务（清理过期分片上传会话）
	service.InitMarketService()

	// 初始化日志OOM自动Dump服务（由 HA Leader 统一启停 monitorLoop）
	service.InitLogOOMAutoDumpService(&third.GlobalConfig.LogOOMAutoDump)

	// 初始化Pod准入OOM钩子无感注入器（in-cluster 模式下自动管理 TLS 与 MutatingWebhookConfiguration）
	service.InitOOMWebhookInjector(&third.GlobalConfig.LogOOMAutoDump)
	if service.OOMInjector != nil {
		if err := service.OOMInjector.Start(); err != nil {
			logger.Error("OOM MutatingWebhook启动失败（回退日志兜底，不影响业务Pod创建）: %v", err)
		}
	}

	// 初始化通用日志查询服务（与自动Dump解耦，供 /api/k8s/logs/query 使用）
	service.InitLogQueryService(&third.GlobalConfig.LogOOMAutoDump)

	// 初始化统一日志探索器服务与团队共享保存视图管理器
	service.InitLogUnifiedService(&third.GlobalConfig.LogOOMAutoDump)
	_ = service.GlobalLogSavedViews()

	// 初始化指标监控与配套 Alertmanager 后端自动识别器（按集群探测 Prometheus / VictoriaMetrics Service）
	service.InitMetricsBackendResolver(&third.GlobalConfig.Metrics)

	// 初始化多集群 Grafana 自动识别与可观测性只读查询服务
	service.InitGrafanaService(&third.GlobalConfig.Grafana)

	// 初始化多集群原生 APM 应用全景、服务地图、双通道链路与持续剖析服务
	service.InitApmService(&third.GlobalConfig.Apm)

	// 初始化统一告警管道（静默/抑制/去重与恢复通知）
	if err := service.InitAlertPipeline(third.GlobalConfig); err != nil {
		logger.Error("统一告警管道初始化失败，告警将不经管道直接发送: %v", err)
	}

	// 通知渠道自定义地址存储（平台设置页管理；配置文件 notifiers 为默认只读）
	if ns, err := service.NewNotifierStore(third.GlobalConfig.NotifiersFile); err != nil {
		logger.Error("通知渠道存储初始化失败: " + err.Error())
	} else {
		service.NotifyStore = ns
	}

	// 初始化平台人工写操作与敏感读取审计日志
	service.InitPlatformAudit(third.GlobalConfig.PlatformAuditFile)

	// 初始化主机资产加密存储与主机命令审计日志（供 Web SSH 终端与 AI MCP 工具共用）
	if err := service.InitHostStore(third.GlobalConfig.HostsFile); err != nil {
		logger.Error("主机资产存储初始化失败: " + err.Error())
	}
	service.InitHostAudit(third.GlobalConfig.HostAuditFile)

	// 初始化 AI agent 服务（支持 HA 远程 Sidecar FS；定时调度 Cron 与分诊后台清理交由 Leader 编排）
	service.InitAgentServiceWithHA(&third.GlobalConfig.Agent, third.GlobalConfig.HA)
	if third.GlobalConfig.Agent.Enabled && service.Agent != nil {
		if err := service.InitAgentSchedulerWithoutStart(service.Agent, &third.GlobalConfig.Agent); err != nil {
			logger.Error("AI 定时任务调度器初始化失败: " + err.Error())
		}
	}
	// 启动统一异步审计写入器（HA + Valkey 走 Redis Streams 消费组，非 HA 走有界内存批量落盘）
	service.StartAuditIngester(appCtx)

	// 初始化告警 AI 分诊执行器（P2）：所有副本可处理人工分析；TTL/孤儿回收及自动分诊清扫由 Leader 托管
	if third.GlobalConfig.Agent.Enabled && service.AlertPipe != nil && service.Agent != nil && service.Agent.Providers != nil {
		reportStore, err := service.NewAgentAlertReportStore(third.GlobalConfig.Agent.InvestigateReportsFile)
		if err != nil {
			logger.Error("分诊报告存储初始化失败: " + err.Error())
		} else {
			cooldown, _ := time.ParseDuration(third.GlobalConfig.Agent.InvestigateNameCooldown)
			if cooldown <= 0 {
				cooldown, _ = time.ParseDuration(third.GlobalConfig.Agent.InvestigateCooldown)
			}
			retention, _ := time.ParseDuration(third.GlobalConfig.Agent.InvestigateReportRetention)
			service.AgentInvest = service.NewAgentInvestigator(service.Agent, reportStore, cooldown, retention)
			service.AgentInvest.EnsureWorker()
			service.AgentInvest.AttachPipeline(service.AlertPipe)
			logger.Info("告警 AI 分诊执行器已就绪（模型与开关在 AI 设置页配置）")
		}
	}

	// 绑定 SLA 运行时配置默认值（支持 ConfigMap + 本地 JSON 持久化热更新）
	service.GlobalSLASettings().BindBaseConfig(third.GlobalConfig)

	// 所有副本保持只读 ClickHouse 连接；DDL 预聚表建表与告警巡检协程由 HA Leader 统一托管
	if third.GlobalConfig.ClickHouse.Host != "" {
		service.StartClickHouseAutoConnect(appCtx, third.GlobalConfig, nil, nil)
	} else {
		if third.GlobalConfig.TrafficAlert.Enabled {
			utils.Error("[Warning]", "大流量告警无法启用：ClickHouse 未配置")
		} else {
			log.Println("大流量告警功能未启用")
		}
		if third.GlobalConfig.NginxAlert.Enabled {
			utils.Error("[Warning]", "Nginx SLA 告警服务无法启用：ClickHouse 未配置")
		} else {
			log.Println("Nginx SLA 告警服务未启用（ClickHouse 未配置）")
		}
	}

	// 启动 HA Lease Leader 编排器（HA 未启用时退化为单机直接启动单活后台任务）
	leaderMgr := service.NewHALeaderManager(third.GlobalConfig, clientSet, service.HALeaderHooks{
		Notifiers:      third.Notifiers,
		EnabledClients: third.EnabledClients,
		StartupTestNotifyFn: func() {
			if third.TestClientsConnection() {
				utils.Success("[Success]", "所有客户端连通性测试成功")
			} else {
				utils.Error("[Failed]", "部分客户端连通性测试失败，将继续启动服务")
			}
		},
	})
	service.SetHALeader(leaderMgr)
	go leaderMgr.Run(appCtx)

	// 启动受 appCtx 优雅停机控制的 Webhook HTTP 服务（:19191）
	go third.StartWebhookServerWithContext(appCtx, third.ServerPort)

	//跨域中间件注册
	r.Use(middle.Cors())
	//全局 Gzip 响应压缩（跳过 WS/SSE/流式下载/小包）
	r.Use(middle.Gzip())
	//静态 token 认证中间件（白名单：/api/login、/ui 静态资源、内部端点）
	r.Use(middle.TokenAuth())
	//平台人工写操作与敏感读取统一审计中间件
	r.Use(middle.PlatformAuditMiddleware())
	//初始化路由
	controller.Router.InitApiRouter(r)
	//托管前端 SPA（/ui），仅在使用 -tags embed_ui 构建时内嵌生效
	controller.RegisterUIRoutes(r)
	//Pod 终端 WebSocket：与主 API 合用同一端口，避免 NodePort/Ingress 场景下
	//还要额外映射一个独立端口（外部端口与容器端口不一致导致连不上）。
	r.GET("/ws", func(c *gin.Context) { service.Terminal.WsHandler(c.Writer, c.Request) })
	r.GET("/ws/ssh", func(c *gin.Context) {
		userID, actor := middle.PrincipalActor(c)
		service.HostTerminal.WsHandlerWithActor(c.Writer, c.Request, userID, actor)
	})
	//启动gin server
	httpBaseCtx, httpBaseCancel := context.WithCancel(context.Background())
	defer httpBaseCancel()
	srv := &http.Server{
		Addr:        config.ListenAddr,
		Handler:     controller.WithAgentLogExportWriteDeadline(r),
		BaseContext: func(net.Listener) context.Context { return httpBaseCtx },
	}
	utils.Success("主 API 服务已启动在: ", config.ListenAddr)
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("listen: %s\n", err)
		}
	}()

	// 优雅关闭：同时监听 SIGINT 与 K8s Pod 终止信号 SIGTERM，先通知流式 SSE 退出并独立分配 HTTP / Leader / 审计排空预算
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	sig := <-quit
	log.Printf("收到关闭信号 (%s)，正在优雅关闭...", sig)

	service.BeginStreamShutdown()
	httpShutdownCtx, httpShutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := srv.Shutdown(httpShutdownCtx); err != nil {
		logger.Error("Gin Server关闭异常: %v", err)
		httpBaseCancel()
		_ = srv.Close()
	}
	httpShutdownCancel()

	// 先排空 Leader 工作器，再排空异步审计写入器，分别使用独立的停机预算。
	leaderShutdownCtx, leaderShutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	leaderMgr.Shutdown(leaderShutdownCtx)
	leaderShutdownCancel()

	auditShutdownCtx, auditShutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	service.ShutdownAuditIngester(auditShutdownCtx)
	auditShutdownCancel()

	appCancel()
	if !waitForLeaderShutdown(leaderMgr.WaitWithTimeout, third.GlobalConfig.HA.Enabled, func() {
		if service.AlertPipe != nil {
			service.AlertPipe.Stop()
		}
	}) {
		return
	}
	if service.LogOOMAutoDump != nil {
		service.LogOOMAutoDump.Stop()
	}
	if service.OOMInjector != nil {
		service.OOMInjector.Stop()
	}
	service.InformerMgr.StopAll()
	if service.ApmSvc != nil {
		service.ApmSvc.Close()
	}
	if err := service.CloseClickHouse(); err != nil {
		logger.Error("关闭ClickHouse连接异常: %v", err)
	}
	if service.AgentSched != nil {
		service.AgentSched.Stop()
	}
	if service.Turns != nil {
		service.Turns.Close()
	}
	if service.Agent != nil {
		service.Agent.Close()
	}
	if service.AlertPipe != nil {
		service.AlertPipe.Stop()
	}
	if err := service.CloseHARuntime(); err != nil {
		logger.Error("关闭 HA PostgreSQL/Valkey 连接异常: %v", err)
	}

	logger.Info("Gin Server退出成功")
}

func waitForLeaderShutdown(wait func(time.Duration) bool, haEnabled bool, stopAlertFlusher func()) bool {
	if wait(3 * time.Second) {
		return true
	}
	logger.Warn("Leader 工作器仍在退出，进程结束后由 Lease 自然过期完成交接")
	if !haEnabled {
		// Reuse the flusher's final snapshot so local writes stay ordered.
		done := make(chan struct{})
		go func() {
			defer close(done)
			stopAlertFlusher()
		}()
		budget := time.NewTimer(3 * time.Second)
		defer budget.Stop()
		select {
		case <-done:
		case <-budget.C:
			logger.Warn("等待单机告警状态最终落盘超时")
		}
	}
	return false
}
