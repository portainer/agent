package http

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/portainer/agent"
	"github.com/portainer/agent/edge"
	"github.com/portainer/agent/exec"
	"github.com/portainer/agent/http/handler"
	"github.com/portainer/agent/kubernetes"
	"github.com/portainer/portainer/api/crypto"
	httpError "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/rs/zerolog/log"
)

// APIServer is the web server exposing the API of an agent.
type APIServer struct {
	addr               string
	port               string
	systemService      agent.SystemService
	clusterService     agent.ClusterService
	signatureService   agent.DigitalSignatureService
	edgeManager        *edge.Manager
	agentTags          *agent.RuntimeConfig
	agentOptions       *agent.Options
	kubeClient         *kubernetes.KubeClient
	kubernetesDeployer *exec.KubernetesDeployer
	containerPlatform  agent.ContainerPlatform
}

// APIServerConfig represents a server configuration
// used to create a new API server
type APIServerConfig struct {
	Addr                 string
	Port                 string
	SystemService        agent.SystemService
	ClusterService       agent.ClusterService
	SignatureService     agent.DigitalSignatureService
	EdgeManager          *edge.Manager
	KubeClient           *kubernetes.KubeClient
	KubernetesDeployer   *exec.KubernetesDeployer
	RuntimeConfiguration *agent.RuntimeConfig
	AgentOptions         *agent.Options
	ContainerPlatform    agent.ContainerPlatform
}

// NewAPIServer returns a pointer to a APIServer.
func NewAPIServer(config *APIServerConfig) *APIServer {
	return &APIServer{
		addr:               config.Addr,
		port:               config.Port,
		systemService:      config.SystemService,
		clusterService:     config.ClusterService,
		signatureService:   config.SignatureService,
		edgeManager:        config.EdgeManager,
		agentTags:          config.RuntimeConfiguration,
		agentOptions:       config.AgentOptions,
		kubeClient:         config.KubeClient,
		kubernetesDeployer: config.KubernetesDeployer,
		containerPlatform:  config.ContainerPlatform,
	}
}

// Start starts a new web server by listening on the specified listenAddr.
func (server *APIServer) Start(edgeMode bool) error {
	config := &handler.Config{
		SystemService:          server.systemService,
		ClusterService:         server.clusterService,
		SignatureService:       server.signatureService,
		RuntimeConfiguration:   server.agentTags,
		EdgeManager:            server.edgeManager,
		KubeClient:             server.kubeClient,
		KubernetesDeployer:     server.kubernetesDeployer,
		UseTLS:                 !edgeMode,
		ContainerPlatform:      server.containerPlatform,
		PullLimitCheckDisabled: server.agentOptions.PullLimitCheckDisabled,
	}

	readTimeout := 120 * time.Second
	if server.agentOptions != nil && server.agentOptions.ReadTimeout > 0 {
		readTimeout = server.agentOptions.ReadTimeout
	}

	httpHandler := handler.NewHandler(config)
	httpServer := &http.Server{
		Addr:         server.addr + ":" + server.port,
		Handler:      httpHandler,
		ReadTimeout:  readTimeout,
		WriteTimeout: 30 * time.Minute,
		IdleTimeout:  15 * time.Minute,
	}

	log.Info().
		Str("server_addr", server.addr).
		Str("server_port", server.port).
		Bool("use_tls", config.UseTLS).
		Dur("read_timeout", readTimeout).
		Str("api_version", agent.Version).
		Msg("starting Agent API server")

	if edgeMode {
		httpServer.Handler = server.edgeHandler(httpHandler)
		return httpServer.ListenAndServe()
	}

	httpServer.TLSConfig = crypto.CreateTLSConfiguration(false)

	go server.securityShutdown(httpServer)

	return httpServer.ListenAndServeTLS(agent.TLSCertPath, agent.TLSKeyPath)
}

func (server *APIServer) securityShutdown(httpServer *http.Server) {
	time.Sleep(server.agentOptions.AgentSecurityShutdown)

	if server.signatureService.IsAssociated() {
		return
	}

	log.Info().
		Dur("timeout", server.agentOptions.AgentSecurityShutdown).
		Msg("shutting down API server as no client was associated after the timeout, keeping alive to prevent restart by docker/kubernetes")

	err := httpServer.Shutdown(context.Background())
	if err != nil {
		log.Fatal().Err(err).Msg("failed shutting down server")
	}
}

func (server *APIServer) edgeHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !server.edgeManager.IsKeySet() {
			httpError.WriteError(w, http.StatusForbidden, "Unable to use the unsecured agent API without Edge key", errors.New("edge key not set"))
			return
		}

		// Do not reset the activity timer for the local /api/metrics endpoint.
		// The evaluator scrapes /api/metrics every 60 s from localhost; counting
		// those self-originated requests as user activity would keep an idle
		// reverse tunnel alive indefinitely.
		if !strings.HasPrefix(r.URL.Path, "/api/metrics") {
			server.edgeManager.ResetActivityTimer()
		}

		next.ServeHTTP(w, r)
	})
}
