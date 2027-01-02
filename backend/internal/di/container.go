package di

import (
	"context"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/repositories"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/services"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/presenters"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/auth"
	repositories_ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	services_ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/services"
)

// Container holds all dependencies for the application
type Container struct {
	// Repositories
	UserRepo repositories_ports.UserRepository

	// Services
	AuthService services_ports.AuthService

	// Use Cases
	AuthenticateUserUC   *auth.AuthenticateUserUseCase
	ValidateAPIKeyUC     *auth.ValidateAPIKeyUseCase
	ValidatePermissionUC *auth.ValidatePermissionUseCase

	// Presenters
	AuthPresenter presenters.AuthPresenter

	// Controllers
	AuthController *controllers.AuthController
	AuthMiddleware *controllers.AuthMiddleware
}

// NewContainer creates and configures a new dependency injection container
func NewContainer() *Container {
	container := &Container{}

	// Initialize repositories
	container.initRepositories()

	// Initialize services
	container.initServices()

	// Initialize use cases
	container.initUseCases()

	// Initialize presenters
	container.initPresenters()

	// Initialize controllers
	container.initControllers()

	// Seed initial data
	container.seedData()

	return container
}

// initRepositories initializes all repository dependencies
func (c *Container) initRepositories() {
	c.UserRepo = repositories.NewMemoryUserRepository()
}

// initServices initializes all service dependencies
func (c *Container) initServices() {
	c.AuthService = services.NewSimpleAuthService()
}

// initUseCases initializes all use case dependencies
func (c *Container) initUseCases() {
	// Auth use cases
	c.AuthenticateUserUC = auth.NewAuthenticateUserUseCase(
		c.UserRepo,
		c.AuthService,
	)

	c.ValidateAPIKeyUC = auth.NewValidateAPIKeyUseCase(
		c.UserRepo,
		c.AuthService,
	)

	c.ValidatePermissionUC = auth.NewValidatePermissionUseCase(
		c.AuthService,
	)
}

// initPresenters initializes all presenter dependencies
func (c *Container) initPresenters() {
	c.AuthPresenter = presenters.NewHTTPAuthPresenter()
}

// initControllers initializes all controller dependencies
func (c *Container) initControllers() {
	c.AuthController = controllers.NewAuthController(
		c.AuthenticateUserUC,
		c.ValidateAPIKeyUC,
		c.ValidatePermissionUC,
		c.AuthPresenter,
	)

	c.AuthMiddleware = controllers.NewAuthMiddleware(
		c.ValidateAPIKeyUC,
		c.AuthPresenter,
	)
}

// seedData seeds initial data for development and testing
func (c *Container) seedData() {
	// Create admin user
	adminUser := entities.NewUser(
		entities.UserID("admin"),
		entities.UserTypeAdmin,
		"admin",
	)

	// Add admin user to auth service
	if simpleAuth, ok := c.AuthService.(*services.SimpleAuthService); ok {
		simpleAuth.AddUser(adminUser)
	}

	// Save admin user to repository
	_ = c.UserRepo.Save(context.TODO(), adminUser)

	// Create regular test user
	testUser := entities.NewUser(
		entities.UserID("user_test"),
		entities.UserTypeRegular,
		"testuser",
	)

	// Add test user to auth service
	if simpleAuth, ok := c.AuthService.(*services.SimpleAuthService); ok {
		simpleAuth.AddUser(testUser)
	}

	// Save test user to repository
	_ = c.UserRepo.Save(context.TODO(), testUser)
}
