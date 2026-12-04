package repository

type Repository interface {
	ProfileRepository
	ExecutionRepository
	ExecutionStorageRepository
	ExecutionVerificationRepository
	RestoreRepository
	UserRepository
	APIKeyRepository
	AuditRepository
	NotificationProviderRepository
	RetentionPolicyRepository
	StorageProviderRepository
}
