package handler

// The exported empty functions in this file are swag documentation anchors.
// Shared dead-letter operations are declared once by order-svc.

// @Summary List sourcing requests
// @Tags sourcing
// @Produce json
// @Security BearerAuth
// @Param status query []string false "Sourcing status; repeatable"
// @Param bid_submitted query bool false "Supplier-only bid-submitted filter"
// @Param win query bool false "Supplier-only current-win filter"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/sourcing [get]
func DocSourcingList() {}

// @Summary Sourcing request detail
// @Tags sourcing
// @Produce json
// @Security BearerAuth
// @Param id path string true "Sourcing request ID"
// @Success 200 {object} object
// @Router /api/v1/sourcing/{id} [get]
func DocSourcingDetail() {}

// @Summary Submit or replace supplier bid
// @Tags sourcing-bids
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Sourcing request ID"
// @Param body body object true "Quote amount and lead days"
// @Success 200 {object} object
// @Router /api/v1/sourcing/{id}/bids [post]
func DocSourcingBid() {}

// @Summary List current supplier's bids
// @Tags sourcing-bids
// @Produce json
// @Security BearerAuth
// @Param win query bool false "Current-win filter"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/sourcing/bids [get]
func DocSourcingBids() {}

// @Summary Select winning supplier
// @Tags sourcing
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Sourcing request ID"
// @Param body body object true "Supplier ID and selection source"
// @Success 200 {object} object
// @Router /api/v1/sourcing/{id}/select [post]
func DocSourcingSelect() {}

// @Summary List active suppliers for manual selection
// @Tags sourcing-suppliers
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/sourcing/suppliers [get]
func DocSourcingSuppliers() {}

// @Summary Supplier bidding statistics
// @Tags sourcing-suppliers
// @Produce json
// @Security BearerAuth
// @Param supplier_id query string false "Supplier user ID"
// @Param time_from query string false "ISO 8601 UTC lower bound"
// @Param time_to query string false "ISO 8601 UTC upper bound"
// @Success 200 {object} object
// @Router /api/v1/sourcing/suppliers/stats [get]
func DocSourcingSupplierStats() {}
