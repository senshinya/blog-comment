package httpapi

type banRequest struct {
	Reason         string `json:"reason"`
	DeleteComments bool   `json:"delete_comments"`
}
