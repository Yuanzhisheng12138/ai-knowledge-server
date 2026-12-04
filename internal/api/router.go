package api

import (
	"net/http"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/auth"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chat"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/observation"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

// Deps 是 API 层依赖。
type Deps struct {
	Config    *config.Config
	Log       zerolog.Logger
	DB        *gorm.DB
	Auth      *auth.Manager
	Knowledge *knowledge.Service
	Documents *document.Service
	Retrieval *retrieval.Service
	RAG       *rag.Service
	Chat      *chat.Service
	// Observations 处理提问附带的监控截图 / 面板链接；为 nil 时该能力关闭。
	Observations  *observation.Service
	GrafanaMCP    *grafana.MCPClient
	GrafanaRouter llm.Client
}

// Server 承载 HTTP handler 的依赖。
type Server struct {
	Deps
}

// NewRouter 注册全部路由与中间件。
func NewRouter(deps Deps) *gin.Engine {
	if deps.Config.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	} else {
		gin.SetMode(gin.DebugMode)
	}

	s := &Server{Deps: deps}
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(requestLogger(deps.Log), recovery(deps.Log))
	r.NoRoute(func(c *gin.Context) {
		fail(c, http.StatusNotFound, CodeNotFound, "route not found")
	})
	r.NoMethod(func(c *gin.Context) {
		fail(c, http.StatusMethodNotAllowed, CodeMethodNotAllowed, "method not allowed")
	})

	r.GET("/health", s.health)

	v1 := r.Group("/api/v1")
	v1.POST("/auth/register", s.register)
	v1.POST("/auth/login", s.login)

	authed := v1.Group("")
	authed.Use(s.requireAuth())
	{
		authed.GET("/auth/me", s.me)
		// 只读模型配置视图：密钥一律不回显。
		authed.GET("/settings/models", s.modelSettings)

		authed.GET("/knowledge-bases", s.listKnowledgeBases)
		authed.POST("/knowledge-bases", s.createKnowledgeBase)
		authed.GET("/knowledge-bases/:id", s.getKnowledgeBase)
		authed.GET("/knowledge-bases/:id/grafana-targets", s.grafanaTargets)
		authed.POST("/knowledge-bases/:id/grafana-targets", s.createGrafanaTarget)
		authed.POST("/knowledge-bases/:id/grafana-targets/panels", s.grafanaPanelOptions)
		authed.GET("/knowledge-bases/:id/grafana-scopes", s.listGrafanaScopes)
		authed.POST("/knowledge-bases/:id/grafana-scopes", s.addGrafanaScope)
		authed.DELETE("/knowledge-bases/:id/grafana-scopes/:scopeID", s.deleteGrafanaScope)
		authed.GET("/knowledge-bases/:id/grafana-mini-dashboards", s.listGrafanaMiniDashboards)
		authed.POST("/knowledge-bases/:id/grafana-mini-dashboards", s.createGrafanaMiniDashboard)
		authed.PUT("/knowledge-bases/:id/grafana-mini-dashboards/:miniID", s.updateGrafanaMiniDashboard)
		authed.DELETE("/knowledge-bases/:id/grafana-mini-dashboards/:miniID", s.deleteGrafanaMiniDashboard)
		authed.POST("/knowledge-bases/:id/grafana-targets/batch", s.createGrafanaTargetBatch)
		authed.POST("/knowledge-bases/:id/grafana-targets/test", s.testGrafanaTarget)
		authed.PUT("/knowledge-bases/:id/grafana-targets/:alias", s.updateGrafanaTarget)
		authed.DELETE("/knowledge-bases/:id/grafana-targets/:alias", s.deleteGrafanaTarget)
		authed.PUT("/knowledge-bases/:id", s.updateKnowledgeBase)
		authed.DELETE("/knowledge-bases/:id", s.deleteKnowledgeBase)

		authed.POST("/knowledge-bases/:id/documents", s.uploadDocument)
		authed.GET("/knowledge-bases/:id/documents", s.listDocuments)
		authed.POST("/knowledge-bases/:id/search", s.searchKnowledgeBase)

		authed.GET("/documents/:id", s.getDocument)
		authed.DELETE("/documents/:id", s.deleteDocument)

		authed.POST("/chat/sessions", s.createChatSession)
		authed.GET("/chat/sessions", s.listChatSessions)
		authed.DELETE("/chat/sessions/:id", s.deleteChatSession)
		authed.GET("/chat/sessions/:id/messages", s.listMessages)
		authed.POST("/chat/sessions/:id/messages", s.postMessage)
		authed.GET("/attachments/:id/content", s.attachmentContent)
	}

	return r
}
