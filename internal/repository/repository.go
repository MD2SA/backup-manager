package repository

type Repository interface {
	ProfileRepository
	ExecutionRepository
	ExecutionStorageRepository
	RestoreRepository
	DrillRepository
	UserRepository
	APIKeyRepository
	AuditRepository
	NotificationProviderRepository
	RetentionPolicyRepository
	StorageProviderRepository
}
