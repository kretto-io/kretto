package controller

import "time"

const (
	// jobStartStateRetry: retry when the status engine has not seen the Job yet
	jobStartStateRetry = 5 * time.Second

	// jobStartRequeueMin is the lower bound of the delayed check retry
	jobStartRequeueMin = time.Second
)
