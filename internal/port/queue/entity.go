package queue

type EmailMessage struct {
	To    string `json:"to"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

type VideoMessage struct {
	UserID  string  `json:"user_id"`
	JobId   string  `json:"job_id"`
	Key     string  `json:"upload_key"`
	Start   float32 `json:"start_time"`
	End     float32 `json:"end_time"`
	Width   int     `json:"width"`
	FPS     int     `json:"fps"`
	Loop    bool    `json:"loop"`
	Retries int     `json:"retries"`
	// LastAttempt is set by the worker when this delivery is the final one
	// in its retry budget, so the service records a permanent failure.
	LastAttempt bool `json:"-"`
}
