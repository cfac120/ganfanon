package handler

// The exported empty functions in this file are swag documentation anchors.
// Shared dead-letter operations are declared once by order-svc.

// @Summary Get registration PoP challenge
// @Tags auth
// @Produce json
// @Success 200 {object} object
// @Router /api/v1/auth/challenge [get]
func DocAuthChallenge() {}

// @Summary Send registration OTP
// @Tags auth
// @Accept json
// @Param body body object true "Email and OTP purpose"
// @Success 204
// @Router /api/v1/auth/otp/send [post]
func DocAuthOTPSend() {}

// @Summary Register customer or supplier
// @Tags auth
// @Accept json
// @Produce json
// @Param body body object true "Registration data with PoP proof"
// @Success 201 {object} object
// @Router /api/v1/auth/register [post]
func DocAuthRegister() {}

// @Summary Login
// @Tags auth
// @Accept json
// @Produce json
// @Param body body object true "Email and password"
// @Success 200 {object} object
// @Router /api/v1/auth/login [post]
func DocAuthLogin() {}

// @Summary Refresh token rotation
// @Tags auth
// @Accept json
// @Produce json
// @Param body body object true "Refresh token"
// @Success 200 {object} object
// @Router /api/v1/auth/refresh [post]
func DocAuthRefresh() {}

// @Summary Logout and revoke refresh tokens
// @Tags auth
// @Security BearerAuth
// @Success 204
// @Router /api/v1/auth/logout [post]
func DocAuthLogout() {}

// @Summary Change password
// @Tags auth
// @Accept json
// @Security BearerAuth
// @Param body body object true "Old and new passwords"
// @Success 204
// @Router /api/v1/auth/change-password [post]
func DocAuthChangePassword() {}

// @Summary Send password-reset OTP
// @Tags auth
// @Accept json
// @Param body body object true "Email"
// @Success 204
// @Router /api/v1/auth/password-reset/otp/send [post]
func DocAuthPasswordResetOTPSend() {}

// @Summary Reset password with OTP
// @Tags auth
// @Accept json
// @Param body body object true "Email, OTP and new password"
// @Success 204
// @Router /api/v1/auth/password-reset [post]
func DocAuthPasswordReset() {}

// @Summary Current user
// @Tags users
// @Produce json
// @Security BearerAuth
// @Success 200 {object} object
// @Router /api/v1/users/me [get]
func DocUsersMe() {}

// @Summary Change current user's name
// @Tags users
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "New name"
// @Success 200 {object} object
// @Router /api/v1/users/me/name [put]
func DocUsersMeName() {}

// @Summary Reissue current user's certificate
// @Tags certificates
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "New public key and PoP proof"
// @Success 200 {object} object
// @Router /api/v1/users/me/certificate/reissue [post]
func DocCertificateReissue() {}

// @Summary List certificates
// @Tags certificates
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/admin/certificates [get]
func DocAdminCertificates() {}

// @Summary Revoke certificate
// @Tags certificates
// @Accept json
// @Security BearerAuth
// @Param cert_id path string true "Certificate ID"
// @Param body body object false "Revocation reason"
// @Success 204
// @Router /api/v1/admin/certificates/{cert_id}/revoke [post]
func DocAdminCertificateRevoke() {}

// @Summary Verify signature for administration
// @Tags certificates
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "Certificate ID, document hash and signature"
// @Success 200 {object} object
// @Router /api/v1/admin/certificates/verify [post]
func DocAdminCertificateVerify() {}

// @Summary List customers
// @Tags customers
// @Produce json
// @Security BearerAuth
// @Param q query string false "Name or email search"
// @Param status query string false "Account status"
// @Param region_id query int false "Region ID"
// @Param sales_id query string false "Sales ID or unassigned"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/admin/customers [get]
func DocAdminCustomers() {}

// @Summary Customer detail
// @Tags customers
// @Produce json
// @Security BearerAuth
// @Param id path string true "Customer user ID"
// @Success 200 {object} object
// @Router /api/v1/admin/customers/{id} [get]
func DocAdminCustomerDetail() {}

// @Summary Bind customer to sales
// @Tags customers
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Customer user ID"
// @Param body body object true "Sales ID"
// @Success 200 {object} object
// @Router /api/v1/admin/customers/{id}/sales [put]
func DocAdminCustomerSales() {}

// @Summary List or create employees
// @Tags employees
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param q query string false "Name, email or employee number"
// @Param role query string false "Internal role"
// @Param status query string false "Account status"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param body body object false "Employee creation data; POST only"
// @Success 200 {object} object
// @Router /api/v1/admin/employees [get]
// @Router /api/v1/admin/employees [post]
func DocAdminEmployees() {}

// @Summary Get or edit employee
// @Tags employees
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Employee user ID"
// @Param body body object false "Employee edits; PUT only"
// @Success 200 {object} object
// @Router /api/v1/admin/employees/{id} [get]
// @Router /api/v1/admin/employees/{id} [put]
func DocAdminEmployeeDetail() {}

// @Summary Employee options
// @Tags employees
// @Produce json
// @Security BearerAuth
// @Param role query string true "Required role; inspector only"
// @Success 200 {object} object
// @Router /api/v1/admin/employees/options [get]
func DocAdminEmployeeOptions() {}

// @Summary Enable or disable employee
// @Tags employees
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Employee user ID"
// @Param body body object true "active or disabled"
// @Success 200 {object} object
// @Router /api/v1/admin/employees/{id}/status [post]
func DocAdminEmployeeStatus() {}

// @Summary Reset employee password
// @Tags employees
// @Security BearerAuth
// @Param id path string true "Employee user ID"
// @Success 204
// @Router /api/v1/admin/employees/{id}/reset-password [post]
func DocAdminEmployeeResetPassword() {}

// @Summary List suppliers
// @Tags suppliers
// @Produce json
// @Security BearerAuth
// @Param q query string false "Name or email search"
// @Param status query string false "Review or account status"
// @Param region_id query int false "Region ID"
// @Param category query string false "Material category code"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/admin/suppliers [get]
func DocAdminSuppliers() {}

// @Summary Get or edit supplier
// @Tags suppliers
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Supplier user ID"
// @Param body body object false "Supplier edits; PUT only"
// @Success 200 {object} object
// @Router /api/v1/admin/suppliers/{id} [get]
// @Router /api/v1/admin/suppliers/{id} [put]
func DocAdminSupplierDetail() {}

// @Summary Approve or reject supplier
// @Tags suppliers
// @Accept json
// @Security BearerAuth
// @Param id path string true "Supplier user ID"
// @Param body body object false "Rejection reason where required"
// @Success 204
// @Router /api/v1/admin/suppliers/{id}/approve [post]
// @Router /api/v1/admin/suppliers/{id}/reject [post]
func DocAdminSupplierReview() {}

// @Summary Enable or disable supplier
// @Tags suppliers
// @Accept json
// @Security BearerAuth
// @Param id path string true "Supplier user ID"
// @Param body body object true "active or disabled"
// @Success 204
// @Router /api/v1/admin/suppliers/{id}/status [post]
func DocAdminSupplierStatus() {}

// @Summary Upsert supplier capability tags
// @Tags suppliers
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Supplier user ID"
// @Param body body object true "Material and quality-standard tags"
// @Success 200 {object} object
// @Router /api/v1/admin/suppliers/{id}/tags [put]
func DocAdminSupplierTags() {}

// @Summary Delete supplier capability tag
// @Tags suppliers
// @Security BearerAuth
// @Param id path string true "Supplier user ID"
// @Param category path string true "Material category code"
// @Success 200
// @Router /api/v1/admin/suppliers/{id}/tags/{category} [delete]
func DocAdminSupplierTagDelete() {}
