package pim

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"time"

	"github.com/mygaru/id-check/pkg/mtls/client"
	"github.com/mygaru/id-hash/cmd/id-hash/internal/core"
	"github.com/valyala/fasthttp"
)

// EXAMPLE IMPLEMENTATION

var (
	uidMapAddr = flag.String("uidMapAddr", "http://localhost:8022", "Uidmap Address")
	pimTimeout = flag.Duration("pimTimeout", 5*time.Minute, "Timeout for sending PIM batch to uidmap")
	// ignore in your implementation. needed for testing case where ID HASH returns 202
	experimentalReturnAccepted = flag.Bool("experimentalReturnAccepted", false, "If true, randomly return 202 Accepted instead of 204 No Content for ~50% of successful PIM requests")

	mtlsEnabled          = flag.Bool("mtlsEnabled", false, "If true, use an mTLS client to send requests to uidmap")
	uidMapMtlsServerName = flag.String("uidMapMtlsServerName", "", "Expected uidmap server certificate name for mTLS. Set only when the server's certificate CN/SANs do not match uidMapAddr host")
)

// uidMapClient sends requests to uidmap. Plain fasthttp client by default,
// replaced by an mTLS client in Init when -mtlsEnabled is set.
var uidMapClient = &fasthttp.Client{}

// Init must be called after flags are parsed and before serving requests.
func Init() {
	if !*mtlsEnabled {
		return
	}

	client.Init()

	c, err := client.NewClient(*uidMapMtlsServerName)
	if err != nil {
		log.Fatalf("Error creating mTLS client for uidmap: %v", err)
	}
	uidMapClient = c

	log.Printf("mTLS enabled for uidmap requests to %s", *uidMapAddr)
}

func HandlerProcessMsisdnRequest(ctx *fasthttp.RequestCtx) {
	if !ctx.IsPost() {
		ctx.SetStatusCode(fasthttp.StatusMethodNotAllowed)
		return
	}

	// Step 1 (validating IP is in requestHandler)

	// 2. Parse request body data into expected batch. If this fails, return 400.
	var batch struct {
		TelcoID   string      `json:"telco_id"`
		PartnerID string      `json:"partner_id"`
		PimID     string      `json:"pim_id"`
		Data      [][2]string `json:"data"` // [phoneNumber, token]
	}

	if err := json.Unmarshal(ctx.PostBody(), &batch); err != nil {
		ctx.Error("failed to parse JSON body", fasthttp.StatusBadRequest)
		return
	}

	log.Printf("Got PIM batch telco=%q pim=%q pid=%q", batch.TelcoID, batch.PimID, batch.PartnerID)

	// 3. Validate PartnerID matches X-ClientID
	clientID := string(ctx.Request.Header.Peek("X-ClientID"))
	if clientID != batch.PartnerID {
		ctx.SetStatusCode(fasthttp.StatusForbidden)
		return
	}

	// 4. Process the mapping from phone number -> telco hash
	mappedData, err := core.ProcessPimBatch(batch.Data)
	if err != nil {
		ctx.Error(fmt.Sprintf("failed to process batch: %v", err), fasthttp.StatusInternalServerError)
		return
	}

	// 5. Build request body to send to UID Mapper
	uidMapperPayload := map[string]interface{}{
		"telco_id":   batch.TelcoID,
		"partner_id": batch.PartnerID,
		"pim_id":     batch.PimID,
		"data":       mappedData,
	}

	payloadBytes, err := json.Marshal(uidMapperPayload)
	if err != nil {
		ctx.Error(fmt.Sprintf("failed to marshal payload: %v", err), fasthttp.StatusInternalServerError)
		return
	}

	// 6. Send request to UID Mapper
	req := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(req)

	req.SetRequestURI(fmt.Sprintf("%s/pim", *uidMapAddr))
	req.Header.SetMethod(fasthttp.MethodPost)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-ClientID", clientID)
	req.SetBody(payloadBytes)

	resp := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseResponse(resp)

	// 7. Process UID Mapper response
	if err := uidMapClient.DoTimeout(req, resp, *pimTimeout); err != nil {
		ctx.Error(fmt.Sprintf("failed to send request to UID Mapper: %v", err), fasthttp.StatusInternalServerError)
		return
	}

	if resp.StatusCode() != fasthttp.StatusNoContent {
		ctx.Error(fmt.Sprintf("UID Mapper returned unexpected status %d: %s", resp.StatusCode(), resp.Body()), fasthttp.StatusInternalServerError)
		return
	}

	if *experimentalReturnAccepted && rand.IntN(2) == 0 {
		ctx.SetStatusCode(fasthttp.StatusAccepted)
		return
	}

	ctx.SetStatusCode(fasthttp.StatusNoContent)
}
