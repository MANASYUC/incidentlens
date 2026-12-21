// Command inventory looks up product stock in the demo database.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/demo"
)

type stockResponse struct {
	ProductID  string `json:"product_id"`
	Available  int    `json:"available"`
	PriceCents int    `json:"price_cents"`
}

func main() {
	rt := demo.Setup("inventory")
	pool, err := pgxpool.New(context.Background(), demo.Env("DEMO_DATABASE_URL", ""))
	if err != nil {
		rt.Logger.Error("connect demo db", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	rt.Route("GET /stock/{productID}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		fault := rt.Fault.Current()
		if fault.ErrorRate > 0 && rt.Fault.ShouldFail() {
			rt.Logger.ErrorContext(ctx, "inventory unavailable (injected)")
			demo.WriteError(w, http.StatusServiceUnavailable, "inventory unavailable")
			return
		}
		if err := demo.Sleep(ctx, time.Duration(fault.DelayMS)*time.Millisecond); err != nil {
			return // the caller gave up; nothing useful to write
		}

		id := r.PathValue("productID")
		var resp stockResponse
		err := rt.DB(ctx, "SELECT products", func(ctx context.Context) error {
			return pool.QueryRow(ctx,
				`SELECT id, stock, price_cents FROM products, pg_sleep($2::float8 / 1000) WHERE id = $1`,
				id, fault.DBDelayMS,
			).Scan(&resp.ProductID, &resp.Available, &resp.PriceCents)
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			demo.WriteError(w, http.StatusNotFound, "unknown product")
		case err != nil:
			rt.Logger.ErrorContext(ctx, "stock lookup failed", "product_id", id, "err", err)
			demo.WriteError(w, http.StatusInternalServerError, "stock lookup failed")
		default:
			demo.WriteJSON(w, http.StatusOK, resp)
		}
	})

	if err := rt.Serve(demo.Env("HTTP_ADDR", ":8082")); err != nil {
		rt.Logger.Error("server exited", "err", err)
		os.Exit(1)
	}
}
