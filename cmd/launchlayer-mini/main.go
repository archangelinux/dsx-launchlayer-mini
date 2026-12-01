package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/api"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/kubevirt"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/nico"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/ops"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

func main() {
	// cancelled by Ctrl-C or SIGTERM; workers finish their current step and the server drains
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err) //status 1
	}
	defer db.Close()

	if err := db.ApplySchema(ctx); err != nil {
		log.Fatal(err)
	}
	log.Println("schema applied")

	verifier, err := api.NewOIDCVerifier(ctx, os.Getenv("OIDC_ISSUER"))
	if err != nil {
		log.Fatal(err)
	}

	engine := &ops.Engine{
		Ops: db, Instances: db, Orgs: db,
		Steps: &ops.Steps{Instances: db, NICo: nicoClient(), VMs: vmClient(), Config: nicoConfig()},
		Lease: 60 * time.Second,
		Poll:  500 * time.Millisecond,
	}
	engineDone := make(chan struct{})
	go func() {
		engine.Run(ctx, envInt("WORKERS", 4))
		close(engineDone)
	}()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	server := &http.Server{Addr: ":" + port, Handler: api.NewRouter(api.NewHandler(db, db, db), verifier, db, db)}
	go func() {
		log.Println("listening on :" + port)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(shutdownCtx)
	<-engineDone
}

// nico-sim takes a fixed token; the dev stack issues them through its Keycloak
func nicoClient() *nico.Client {
	var tokens nico.TokenSource
	if t := os.Getenv("NICO_STATIC_TOKEN"); t != "" {
		tokens = nico.StaticToken(t)
	} else {
		tokens = &nico.KeycloakPasswordSource{
			TokenURL:     os.Getenv("NICO_TOKEN_URL"),
			ClientID:     os.Getenv("NICO_CLIENT_ID"),
			ClientSecret: os.Getenv("NICO_CLIENT_SECRET"),
			Username:     os.Getenv("NICO_USERNAME"),
			Password:     os.Getenv("NICO_PASSWORD"),
		}
	}
	return nico.New(os.Getenv("NICO_URL"), os.Getenv("NICO_ORG"), tokens).WithAPIName(os.Getenv("NICO_API_NAME"))
}

// the KubeVirt cluster from KUBECONFIG; without one, vm creates fail with a clear reason
func vmClient() ops.VirtualMachines {
	c, err := kubevirt.New(os.Getenv("KUBECONFIG"))
	if err != nil {
		log.Printf("kubevirt: no cluster configured (%v); vm instances will fail", err)
		return nil
	}
	return c
}

// maps our catalog names to the ids NICo's dev stack assigned, from .env
func nicoConfig() ops.Config {
	return ops.Config{
		VMImages: map[string]string{
			"ubuntu-24.04": envOr("KUBEVIRT_IMAGE_UBUNTU_24_04", "quay.io/containerdisks/ubuntu:24.04"),
			"cirros":       envOr("KUBEVIRT_IMAGE_CIRROS", "quay.io/kubevirt/cirros-container-disk-demo:v1.10.0"),
		},
		VMMemory: map[string]string{"vm-small": "512Mi", "vm-medium": "1Gi"},
		SiteID:   os.Getenv("NICO_SITE_ID"),
		VPCID:    os.Getenv("NICO_VPC_ID"),
		SubnetID: os.Getenv("NICO_SUBNET_ID"),
		VPCType:  os.Getenv("NICO_VPC_TYPE"),
		InstanceTypes: map[string]string{
			"bm-gpu-8x": os.Getenv("NICO_INSTANCE_TYPE_BM_GPU_8X"),
		},
		OperatingSystems: map[string]string{
			"ubuntu-24.04": os.Getenv("NICO_OS_UBUNTU_24_04"),
		},
		Poll:         5 * time.Second,
		ReadyTimeout: 15 * time.Minute,
	}
}

func envInt(name string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
