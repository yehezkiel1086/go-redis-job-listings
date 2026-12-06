package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"time"

	"github.com/yehezkiel1086/go-redis-job-listings/internal/adapter/config"
	"github.com/yehezkiel1086/go-redis-job-listings/internal/adapter/storage/postgres"
	"github.com/yehezkiel1086/go-redis-job-listings/internal/adapter/storage/redis"
	"github.com/yehezkiel1086/go-redis-job-listings/internal/core/domain"
	"github.com/yehezkiel1086/go-redis-job-listings/internal/core/util"
	"gorm.io/gorm/clause"
)

var (
	firstNames = []string{
		"Alex", "Jordan", "Taylor", "Morgan", "Casey", "Riley", "Jamie", "Avery",
		"Quinn", "Skyler", "Charlie", "Dakota", "Reese", "Rowan", "Sage", "Emerson",
		"Budi", "Siti", "Andi", "Dewi", "Rizky", "Putri", "Fajar", "Nadia",
	}
	lastNames = []string{
		"Smith", "Johnson", "Williams", "Brown", "Jones", "Garcia", "Miller", "Davis",
		"Rodriguez", "Martinez", "Hernandez", "Lopez", "Gonzalez", "Wilson", "Anderson",
		"Pratama", "Saputra", "Wijaya", "Kusuma", "Santoso", "Hidayat", "Permata", "Nugroho",
	}
	jobTitles = []string{
		"Backend Go Engineer", "Senior Software Engineer", "Full Stack Developer",
		"Frontend React Developer", "DevOps Engineer", "Site Reliability Engineer",
		"Data Engineer", "Machine Learning Engineer", "Cloud Architect",
		"Platform Engineer", "Distributed Systems Engineer", "API Developer",
		"QA Automation Engineer", "Security Engineer", "Mobile Engineer",
		"Product Engineer", "Database Administrator", "Technical Lead",
	}
	companies = []string{
		"Acme Corp", "Globex", "Initech", "Umbrella Tech", "Stark Industries",
		"Wayne Enterprises", "Hooli", "Pied Piper", "Nusantara Cloud", "Garuda Labs",
		"Merdeka Digital", "KopiCode", "ByteWorks", "Nexus Systems", "Vertex AI",
		"Hyperion Data", "Pulseware", "Orbit Innovations",
	}
	locations = []string{
		"Remote", "Jakarta, Indonesia", "Bandung, Indonesia", "Surabaya, Indonesia",
		"Singapore", "San Francisco, CA", "New York, NY", "Austin, TX",
		"London, UK", "Berlin, Germany", "Tokyo, Japan", "Sydney, Australia",
	}
	jobTypes = []domain.JobType{
		domain.JobTypeFullTime,
		domain.JobTypePartTime,
		domain.JobTypeContract,
		domain.JobTypeInternship,
		domain.JobTypeRemote,
	}
	expLevels = []domain.ExperienceLevel{
		domain.ExperienceLevelJunior,
		domain.ExperienceLevelMid,
		domain.ExperienceLevelSenior,
		domain.ExperienceLevelLead,
	}
	enrollStatuses = []domain.EnrollmentStatus{
		domain.StatusPending,
		domain.StatusAccepted,
		domain.StatusRejected,
	}
	techStacks = []string{
		"Go, PostgreSQL, Redis, Docker, Kubernetes",
		"Go, Gin, gRPC, Kafka, Microservices",
		"Go, GraphQL, Redis, AWS, Terraform",
		"TypeScript, React, Next.js, Go, PostgreSQL",
		"Python, Go, Redis, ClickHouse, Airflow",
	}
)

func handleError(err error, msg string) {
	if err != nil {
		slog.Error(msg, "error", err)
		os.Exit(1)
	}
}

func main() {
	numUsers := flag.Int("users", 500, "number of users to generate")
	numJobs := flag.Int("jobs", 10000, "number of jobs to generate")
	numEnrollments := flag.Int("enrollments", 20000, "number of enrollments to generate")
	batchSize := flag.Int("batch", 500, "batch size for bulk inserts")
	reset := flag.Bool("reset", false, "truncate existing tables and clear Redis cache before seeding")
	flag.Parse()

	start := time.Now()

	conf, err := config.New()
	handleError(err, "failed to load .env configs")

	ctx := context.Background()

	db, err := postgres.New(ctx, conf.DB)
	handleError(err, "failed to connect to postgres")

	err = db.Migrate(&domain.User{}, &domain.Job{}, &domain.Enrollment{})
	handleError(err, "failed to migrate postgres db")

	gormDB := db.GetDB()

	if *reset {
		slog.Info("resetting existing database tables...")
		err = gormDB.Exec("TRUNCATE TABLE enrollments, jobs, users RESTART IDENTITY CASCADE").Error
		handleError(err, "failed to truncate tables")
	}

	// Hash a single shared demo password once so bulk user generation stays fast.
	hashedPassword, err := util.HashPassword([]byte("password123"))
	handleError(err, "failed to hash default password")
	passwordHash := string(hashedPassword)

	// 1. Seed Users (always ensure demo admin & demo user exist)
	slog.Info("seeding users...", "count", *numUsers)
	users := buildUsers(*numUsers, passwordHash)
	if len(users) > 0 {
		err = gormDB.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(users, *batchSize).Error
		handleError(err, "failed to seed users")
	}

	var allUsers []domain.User
	err = gormDB.Select("id", "role").Find(&allUsers).Error
	handleError(err, "failed to fetch user IDs")
	if len(allUsers) == 0 {
		slog.Error("no users available to associate with jobs")
		os.Exit(1)
	}

	var adminIDs []uint
	var userIDs []uint
	for _, u := range allUsers {
		userIDs = append(userIDs, u.ID)
		if u.Role == domain.RoleAdmin {
			adminIDs = append(adminIDs, u.ID)
		}
	}
	if len(adminIDs) == 0 {
		adminIDs = userIDs
	}

	// 2. Seed Jobs
	slog.Info("seeding jobs...", "count", *numJobs)
	jobs := buildJobs(*numJobs, adminIDs)
	if len(jobs) > 0 {
		err = gormDB.CreateInBatches(jobs, *batchSize).Error
		handleError(err, "failed to seed jobs")
	}

	var jobIDs []uint
	err = gormDB.Model(&domain.Job{}).Pluck("id", &jobIDs).Error
	handleError(err, "failed to fetch job IDs")

	// 3. Seed Enrollments
	if len(jobIDs) > 0 && *numEnrollments > 0 {
		slog.Info("seeding enrollments...", "count", *numEnrollments)
		enrollments := buildEnrollments(*numEnrollments, userIDs, jobIDs)
		if len(enrollments) > 0 {
			err = gormDB.CreateInBatches(enrollments, *batchSize).Error
			handleError(err, "failed to seed enrollments")
		}
	}

	// 4. Clear cached lists in Redis so subsequent reads reflect newly seeded data
	if cache, err := redis.New(ctx, conf.Redis); err != nil {
		slog.Warn("could not connect to redis to clear cache (skipping)", "error", err)
	} else {
		defer cache.Close()
		for _, pattern := range []string{"user:*", "job:*", "enrollment:*"} {
			if err := cache.DeleteByPrefix(ctx, pattern); err != nil {
				slog.Warn("failed to clear redis cache pattern", "pattern", pattern, "error", err)
			}
		}
		slog.Info("cleared cached entries in redis")
	}

	slog.Info("database seeding completed",
		"users_total", len(allUsers),
		"jobs_created", len(jobs),
		"enrollments_target", *numEnrollments,
		"elapsed", time.Since(start).Round(time.Millisecond),
	)
}

func buildUsers(count int, passwordHash string) []domain.User {
	if count <= 0 {
		return nil
	}

	runTag := time.Now().UnixNano()
	users := make([]domain.User, 0, count)

	// Predictable demo accounts for quick manual testing (password: "password123")
	users = append(users,
		domain.User{
			Email:    "admin@example.com",
			Password: passwordHash,
			Name:     "Demo Admin",
			Role:     domain.RoleAdmin,
		},
		domain.User{
			Email:    "user@example.com",
			Password: passwordHash,
			Name:     "Demo User",
			Role:     domain.RoleUser,
		},
	)

	for i := 2; i < count; i++ {
		first := firstNames[rand.IntN(len(firstNames))]
		last := lastNames[rand.IntN(len(lastNames))]
		role := domain.RoleUser
		if i%10 == 0 {
			role = domain.RoleAdmin
		}

		users = append(users, domain.User{
			Email:    fmt.Sprintf("seed.%d.%d@example.com", runTag, i),
			Password: passwordHash,
			Name:     fmt.Sprintf("%s %s", first, last),
			Role:     role,
		})
	}

	return users
}

func buildJobs(count int, posterIDs []uint) []domain.Job {
	if count <= 0 {
		return nil
	}

	jobs := make([]domain.Job, 0, count)
	for i := 0; i < count; i++ {
		title := jobTitles[rand.IntN(len(jobTitles))]
		company := companies[rand.IntN(len(companies))]
		location := locations[rand.IntN(len(locations))]
		jobType := jobTypes[rand.IntN(len(jobTypes))]
		expLevel := expLevels[rand.IntN(len(expLevels))]
		stack := techStacks[rand.IntN(len(techStacks))]

		salaryMin := float64((rand.IntN(10) + 4) * 10000)
		salaryMax := salaryMin + float64((rand.IntN(6)+1)*10000)

		jobs = append(jobs, domain.Job{
			UserID:          posterIDs[rand.IntN(len(posterIDs))],
			Title:           fmt.Sprintf("%s #%d", title, i+1),
			Company:         company,
			Location:        location,
			Type:            jobType,
			ExperienceLevel: expLevel,
			Description:     fmt.Sprintf("%s is hiring a %s (%s) in %s. You will build high-throughput services and caching layers with %s.", company, title, expLevel, location, stack),
			Requirements:    fmt.Sprintf("Experience with %s. Strong understanding of REST APIs and caching.", stack),
			SalaryMin:       salaryMin,
			SalaryMax:       salaryMax,
			IsActive:        rand.IntN(10) != 0, // 90% active
		})
	}

	return jobs
}

func buildEnrollments(count int, userIDs, jobIDs []uint) []domain.Enrollment {
	if count <= 0 || len(userIDs) == 0 || len(jobIDs) == 0 {
		return nil
	}

	enrollments := make([]domain.Enrollment, 0, count)
	for i := 0; i < count; i++ {
		enrollments = append(enrollments, domain.Enrollment{
			UserID: userIDs[rand.IntN(len(userIDs))],
			JobID:  jobIDs[rand.IntN(len(jobIDs))],
			Status: enrollStatuses[rand.IntN(len(enrollStatuses))],
		})
	}

	return enrollments
}
