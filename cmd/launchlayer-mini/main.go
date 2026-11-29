package main

import (
	"context"
	"log"
	"net/http"
	"os"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/api"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

func main() {
	ctx := context.Background()

	db, err := store.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err) //status 1
	}
	defer db.Close()

	if err := db.ApplySchema(ctx); err != nil {
		log.Fatal(err)
	}
	log.Println("schema applied")

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	verifier, err := api.NewOIDCVerifier(ctx, os.Getenv("OIDC_ISSUER"))
	if err != nil {
		log.Fatal(err)
	}
	router := api.NewRouter(api.NewHandler(db), verifier, db)
	log.Println("listening on :" + port)
	log.Fatal(http.ListenAndServe(":"+port, router))
}
