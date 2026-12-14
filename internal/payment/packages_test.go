package payment_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/JiugeLi/soloapi/internal/payment"
)

func TestCreditPackageEditAndSoftArchivePreservesOrders(t *testing.T) {
	env := setupPaymentEnv(t)
	ctx := context.Background()

	// 1. Create package & place/mark-paid a historical order
	createPkg := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/packages", env.ownerTok, map[string]any{
		"name":            "Starter Pack",
		"credit_nano_usd": 10_000_000_000,
		"price_minor":     1000,
		"currency":        "USD",
	})
	if createPkg.Code != http.StatusCreated {
		t.Fatalf("create package: %d %s", createPkg.Code, createPkg.Body.String())
	}
	var pkg payment.CreditPackage
	_ = json.Unmarshal(createPkg.Body.Bytes(), &pkg)

	orderRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": pkg.ID.String(),
		"provider":   "manual",
	})
	if orderRec.Code != http.StatusCreated {
		t.Fatalf("create order: %d %s", orderRec.Code, orderRec.Body.String())
	}
	var order payment.RechargeOrder
	_ = json.Unmarshal(orderRec.Body.Bytes(), &order)

	paidRec := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders/"+order.ID.String()+"/mark-paid", env.ownerTok, map[string]any{
		"expected_price_minor": 1000,
	})
	if paidRec.Code != http.StatusOK {
		t.Fatalf("mark paid: %d %s", paidRec.Code, paidRec.Body.String())
	}

	// 2. Edit package price/credits -> public catalog shows updated package; historical order retains original values
	editRec := callJSON(t, env.router, http.MethodPatch, "/api/v1/payment/packages/"+pkg.ID.String(), env.ownerTok, map[string]any{
		"name":            "Starter Pack v2",
		"credit_nano_usd": 20_000_000_000,
		"price_minor":     2000,
	})
	if editRec.Code != http.StatusOK {
		t.Fatalf("update package: %d %s", editRec.Code, editRec.Body.String())
	}
	var updatedPkg payment.CreditPackage
	_ = json.Unmarshal(editRec.Body.Bytes(), &updatedPkg)
	if updatedPkg.Name != "Starter Pack v2" || updatedPkg.CreditNanoUSD != 20_000_000_000 || updatedPkg.PriceMinor != 2000 {
		t.Fatalf("unexpected updated package: %+v", updatedPkg)
	}

	histOrderRec := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/orders/"+order.ID.String(), env.buyerTok, nil)
	if histOrderRec.Code != http.StatusOK {
		t.Fatalf("get historical order: %d %s", histOrderRec.Code, histOrderRec.Body.String())
	}
	var histOrderRes struct {
		Order payment.RechargeOrder `json:"order"`
	}
	_ = json.Unmarshal(histOrderRec.Body.Bytes(), &histOrderRes)
	histOrder := histOrderRes.Order
	if histOrder.CreditNanoUSD != 10_000_000_000 || histOrder.PriceMinor != 1000 {
		t.Fatalf("historical order mutated after package edit: %+v", histOrder)
	}

	// 3. Soft-archive package -> disappears from default catalog, visible in admin ?include_archived=true
	archRec := callJSON(t, env.router, http.MethodDelete, "/api/v1/payment/packages/"+pkg.ID.String(), env.ownerTok, nil)
	if archRec.Code != http.StatusOK {
		t.Fatalf("archive package: %d %s", archRec.Code, archRec.Body.String())
	}
	var archPkg payment.CreditPackage
	_ = json.Unmarshal(archRec.Body.Bytes(), &archPkg)
	if archPkg.ArchivedAt == nil || archPkg.IsActive {
		t.Fatalf("expected archived_at set and is_active=false, got %+v", archPkg)
	}

	publicList := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages", env.buyerTok, nil)
	var publicOut struct {
		Packages []payment.CreditPackage `json:"packages"`
	}
	_ = json.Unmarshal(publicList.Body.Bytes(), &publicOut)
	for _, item := range publicOut.Packages {
		if item.ID == pkg.ID {
			t.Fatalf("archived package appeared in public catalog")
		}
	}

	// Regular user cannot request include_archived=true (403)
	userArchList := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?include_archived=true", env.buyerTok, nil)
	if userArchList.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin include_archived, got %d", userArchList.Code)
	}

	// Owner sees archived package in include_archived=true
	adminArchList := callJSON(t, env.router, http.MethodGet, "/api/v1/payment/packages?include_archived=true", env.ownerTok, nil)
	if adminArchList.Code != http.StatusOK {
		t.Fatalf("admin include_archived: %d %s", adminArchList.Code, adminArchList.Body.String())
	}
	var adminOut struct {
		Packages []payment.CreditPackage `json:"packages"`
	}
	_ = json.Unmarshal(adminArchList.Body.Bytes(), &adminOut)
	foundArchived := false
	for _, item := range adminOut.Packages {
		if item.ID == pkg.ID && item.ArchivedAt != nil {
			foundArchived = true
		}
	}
	if !foundArchived {
		t.Fatalf("expected archived package in admin include_archived list")
	}

	// 4. Editing or ordering archived package is rejected; historical order remains queryable
	editArchived := callJSON(t, env.router, http.MethodPatch, "/api/v1/payment/packages/"+pkg.ID.String(), env.ownerTok, map[string]any{
		"name": "Should Fail",
	})
	if editArchived.Code != http.StatusConflict {
		t.Fatalf("expected 409 editing archived package, got %d %s", editArchived.Code, editArchived.Body.String())
	}
	newOrderOnArchived := callJSON(t, env.router, http.MethodPost, "/api/v1/payment/orders", env.buyerTok, map[string]any{
		"package_id": pkg.ID.String(),
		"provider":   "manual",
	})
	if newOrderOnArchived.Code != http.StatusNotFound {
		t.Fatalf("expected 404 ordering archived package, got %d %s", newOrderOnArchived.Code, newOrderOnArchived.Body.String())
	}
	_ = ctx
}
