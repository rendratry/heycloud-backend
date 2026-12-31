package domain

// DayVisits counts the people who opened a service on one day.
type DayVisits struct {
	DeploymentID int64
	// Day is midnight in Jakarta.
	Day       int64
	Visitors  int64
	PageViews int64
}
