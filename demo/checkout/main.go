// Command checkout handles a customer checkout by calling inventory, then
// payment, each with its own deadline inside an overall request budget.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/MANASYUC/incidentlens/internal/demo"
)

// Deadline budget. Inventory + payment must fit inside the total, so a slow
// dependency produces a timeout instead of a request that hangs forever.
const (
	totalBudget      = 2500 * time.Millisecond
	inventoryTimeout = 800 * time.Millisecond
	paymentTimeout   = 1500 * time.Millisecond
)

type checkoutRequest struct {
	UserID    string `json:"user_id"`
	ProductID string `json:"product_id"`
}

type stock struct {
	Available  int `json:"available"`
	PriceCents int `json:"price_cents"`
}

func main() {
	rt := demo.Setup("checkout")
	inventoryURL := demo.Env("INVENTORY_URL", "http://localhost:8082")
	paymentURL := demo.Env("PAYMENT_URL", "http://localhost:8081")
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}

	rt.Route("POST /checkout", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), totalBudget)
		defer cancel()

		var req checkoutRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil ||
			req.UserID == "" || req.ProductID == "" {
			demo.WriteError(w, http.StatusBadRequest, "user_id and product_id are required")
			return
		}
		if rt.Fault.ShouldFail() {
			rt.Logger.ErrorContext(ctx, "checkout unavailable (injected)")
			demo.WriteError(w, http.StatusServiceUnavailable, "checkout unavailable")
			return
		}

		// 1. Inventory
		inv, err := rt.Call(ctx, client, "inventory", http.MethodGet, inventoryURL+"/stock/"+req.ProductID, inventoryTimeout, nil)
		if err != nil {
			fail(rt, ctx, w, "inventory", err)
			return
		}
		switch {
		case inv.Status == http.StatusNotFound:
			demo.WriteError(w, http.StatusNotFound, "unknown product")
			return
		case inv.Status != http.StatusOK:
			rt.Logger.ErrorContext(ctx, "inventory returned an error", "status", inv.Status)
			demo.WriteError(w, http.StatusBadGateway, "inventory unavailable")
			return
		}
		var s stock
		if err := json.Unmarshal(inv.Body, &s); err != nil {
			demo.WriteError(w, http.StatusBadGateway, "bad inventory response")
			return
		}
		if s.Available <= 0 {
			rt.Logger.InfoContext(ctx, "checkout rejected: out of stock", "product_id", req.ProductID)
			demo.WriteError(w, http.StatusConflict, "out of stock")
			return
		}

		// 2. Payment
		pay, err := rt.Call(ctx, client, "payment", http.MethodPost, paymentURL+"/authorize", paymentTimeout, map[string]any{
			"user_id": req.UserID, "product_id": req.ProductID, "amount_cents": s.PriceCents,
		})
		if err != nil {
			fail(rt, ctx, w, "payment", err)
			return
		}
		if pay.Status != http.StatusOK {
			rt.Logger.ErrorContext(ctx, "payment returned an error", "status", pay.Status)
			demo.WriteError(w, http.StatusBadGateway, "payment failed")
			return
		}

		rt.Logger.InfoContext(ctx, "checkout completed", "product_id", req.ProductID)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pay.Body)
	})

	if err := rt.Serve(demo.Env("HTTP_ADDR", ":8083")); err != nil {
		rt.Logger.Error("server exited", "err", err)
		os.Exit(1)
	}
}

// fail maps a dependency error to a status: 504 for a deadline, 502 otherwise.
func fail(rt *demo.Runtime, ctx context.Context, w http.ResponseWriter, dep string, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		rt.Logger.ErrorContext(ctx, dep+" call timed out", "err", err)
		demo.WriteError(w, http.StatusGatewayTimeout, dep+" timed out")
		return
	}
	rt.Logger.ErrorContext(ctx, dep+" call failed", "err", err)
	demo.WriteError(w, http.StatusBadGateway, dep+" unavailable")
}
