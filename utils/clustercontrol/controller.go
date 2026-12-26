package clustercontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-querystring/query"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

type non200StatusCodeError struct {
	StatusCode int
	Message    string
}

func (e *non200StatusCodeError) Error() string {
	return fmt.Sprintf("non-200 status code encountered: %d %s", e.StatusCode, e.Message)
}

type Controller struct {
	Logger     *zap.Logger
	Endpoint   string
	retryDelay time.Duration
}

func (c *Controller) doReq(ctx context.Context, req *http.Request, out interface{}) error {
	client := &http.Client{}

	req.SetBasicAuth("Administrator", "password")

	resp, err := client.Do(req)
	if err != nil {
		return errors.Wrap(err, "failed to do request")
	}

	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bytes, _ := io.ReadAll(resp.Body)

		return &non200StatusCodeError{
			StatusCode: resp.StatusCode,
			Message:    string(bytes),
		}
	}

	if out != nil {
		switch out := out.(type) {
		case *[]byte:
			bytes, err := io.ReadAll(resp.Body)
			if err != nil {
				return errors.Wrap(err, "failed to read response body")
			}

			*out = bytes
		default:
			dec := json.NewDecoder(resp.Body)
			err = dec.Decode(out)
			if err != nil {
				return errors.Wrap(err, "failed to decode response")
			}
		}
	}

	return nil
}

func defaultShouldRetry(err error) bool {
	var non200Err *non200StatusCodeError
	if errors.As(err, &non200Err) {
		if non200Err.StatusCode >= 400 && non200Err.StatusCode < 500 {
			return false
		}
	}
	return true
}

// ns_server's addNode handler maps all ns_cluster errors except
// cannot_acquire_lock (503) and unknown_group (404) to HTTP 400, including
// upstream 5xx and transport failures from /engageCluster2 and /completeJoin.
func shouldRetryAddNode(err error) bool {
	var non200Err *non200StatusCodeError
	if errors.As(err, &non200Err) {
		if non200Err.StatusCode == http.StatusBadRequest {
			return true
		}
		if non200Err.StatusCode >= 400 && non200Err.StatusCode < 500 {
			return false
		}
	}
	return true
}

func (c *Controller) doRetriableReq(ctx context.Context, makeReq func() (*http.Request, error), maxRetries int, out interface{}) error {
	return c.doRetriableReqWithPolicy(ctx, makeReq, maxRetries, defaultShouldRetry, out)
}

func (c *Controller) doRetriableReqWithPolicy(
	ctx context.Context,
	makeReq func() (*http.Request, error),
	maxRetries int,
	shouldRetry func(error) bool,
	out interface{},
) error {
	delay := c.retryDelay
	if delay <= 0 {
		delay = 1 * time.Second
	}

	retryNum := 0
	for {
		req, err := makeReq()
		if err != nil {
			return errors.Wrap(err, "failed to build request")
		}

		err = c.doReq(ctx, req, out)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			if !shouldRetry(err) {
				return errors.Wrap(err, "failed to execute request")
			}

			if maxRetries == 0 {
				return err
			}

			if retryNum >= maxRetries {
				return errors.Wrap(err, fmt.Sprintf("failed after %d retries", maxRetries))
			}

			c.Logger.Debug("request failed, retrying",
				zap.Int("retryNum", retryNum),
				zap.Error(err),
			)
			retryNum++

			select {
			case <-time.After(delay):
				// continue
			case <-ctx.Done():
				return ctx.Err()
			}

			continue
		}

		return nil
	}
}

func (c *Controller) doGet(ctx context.Context, path string, out interface{}) error {
	maxRetries := 10
	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+path, nil)
	}, maxRetries, out)
}

func (c *Controller) doDelete(ctx context.Context, path string, out interface{}) error {
	maxRetries := 10
	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodDelete, c.Endpoint+path, nil)
	}, maxRetries, out)
}

func (c *Controller) doFormReq(ctx context.Context, method string, path string, data url.Values, allowRetries bool, out interface{}) error {
	encodedData := data.Encode()

	maxRetries := 10
	if !allowRetries {
		maxRetries = 0
	}

	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, c.Endpoint+path, strings.NewReader(encodedData))
		if err != nil {
			return nil, err
		}

		req.Header.Add("Content-Type", "application/x-www-form-urlencoded")

		return req, nil
	}, maxRetries, out)
}

func (c *Controller) doFormPost(ctx context.Context, path string, data url.Values, allowRetries bool, out interface{}) error {
	return c.doFormReq(ctx, http.MethodPost, path, data, allowRetries, out)
}

func (c *Controller) doFormPut(ctx context.Context, path string, data url.Values, allowRetries bool, out interface{}) error {
	return c.doFormReq(ctx, http.MethodPut, path, data, allowRetries, out)
}

func (c *Controller) doJsonReq(ctx context.Context, method string, path string, data any, allowRetries bool, out interface{}) error {
	encodedData, err := json.Marshal(data)
	if err != nil {
		return err
	}

	maxRetries := 10
	if !allowRetries {
		maxRetries = 0
	}

	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, c.Endpoint+path, bytes.NewReader(encodedData))
		if err != nil {
			return nil, err
		}

		req.Header.Add("Content-Type", "application/json")

		return req, nil
	}, maxRetries, out)
}

func (c *Controller) doJsonPost(ctx context.Context, path string, data any, allowRetries bool, out interface{}) error {
	return c.doJsonReq(ctx, http.MethodPost, path, data, allowRetries, out)
}

func (c *Controller) Ping(ctx context.Context) error {
	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/pools", nil)
	}, 0, nil)
}

type NodeInitOptions struct {
	Hostname string
	Afamily  string
}

func (c *Controller) NodeInit(ctx context.Context, opts *NodeInitOptions) error {
	form := make(url.Values)
	if opts.Hostname != "" {
		form.Add("hostname", opts.Hostname)
	}
	if opts.Afamily != "" {
		form.Add("afamily", opts.Afamily)
	}
	return c.doFormPost(ctx, "/nodeInit", form, true, nil)
}

type UpdateDefaultPoolOptions struct {
	ClusterName           string
	KvMemoryQuotaMB       int
	IndexMemoryQuotaMB    int
	FtsMemoryQuotaMB      int
	CbasMemoryQuotaMB     int
	EventingMemoryQuotaMB int
}

func (c *Controller) UpdateDefaultPool(ctx context.Context, opts *UpdateDefaultPoolOptions) error {
	form := make(url.Values)
	if opts.ClusterName != "" {
		form.Add("clusterName", opts.ClusterName)
	}
	if opts.KvMemoryQuotaMB > 0 {
		form.Add("memoryQuota", fmt.Sprintf("%d", opts.KvMemoryQuotaMB))
	}
	if opts.IndexMemoryQuotaMB > 0 {
		form.Add("indexMemoryQuota", fmt.Sprintf("%d", opts.IndexMemoryQuotaMB))
	}
	if opts.FtsMemoryQuotaMB > 0 {
		form.Add("ftsMemoryQuota", fmt.Sprintf("%d", opts.FtsMemoryQuotaMB))
	}
	if opts.CbasMemoryQuotaMB > 0 {
		form.Add("cbasMemoryQuota", fmt.Sprintf("%d", opts.CbasMemoryQuotaMB))
	}
	if opts.EventingMemoryQuotaMB > 0 {
		form.Add("eventingMemoryQuota", fmt.Sprintf("%d", opts.EventingMemoryQuotaMB))
	}
	return c.doFormPost(ctx, "/pools/default", form, true, nil)
}

type EnableExternalListenerOptions struct {
	Afamily        string
	NodeEncryption string
}

func (c *Controller) EnableExternalListener(ctx context.Context, opts *EnableExternalListenerOptions) error {
	form := make(url.Values)
	if opts.Afamily != "" {
		form.Add("afamily", opts.Afamily)
	}
	if opts.NodeEncryption != "" {
		form.Add("nodeEncryption", opts.NodeEncryption)
	}
	return c.doFormPost(ctx, "/node/controller/enableExternalListener", form, true, nil)
}

type SetupNetConfigOptions struct {
	Afamily        string
	NodeEncryption string
}

func (c *Controller) SetupNetConfig(ctx context.Context, opts *SetupNetConfigOptions) error {
	form := make(url.Values)
	if opts.Afamily != "" {
		form.Add("afamily", opts.Afamily)
	}
	if opts.NodeEncryption != "" {
		form.Add("nodeEncryption", opts.NodeEncryption)
	}
	return c.doFormPost(ctx, "/node/controller/setupNetConfig", form, true, nil)
}

func (c *Controller) DisableUnusedExternalListeners(ctx context.Context) error {
	return c.doFormPost(ctx, "/node/controller/disableUnusedExternalListeners", url.Values{}, true, nil)
}

type UpdateIndexSettingsOptions struct {
	StorageMode string
}

func (c *Controller) UpdateIndexSettings(ctx context.Context, opts *UpdateIndexSettingsOptions) error {
	form := make(url.Values)
	if opts.StorageMode != "" {
		form.Add("storageMode", opts.StorageMode)
	}
	return c.doFormPost(ctx, "/settings/indexes", form, true, nil)
}

type UpdateWebSettingsOptions struct {
	Username string
	Password string
}

func (c *Controller) UpdateWebSettings(ctx context.Context, opts *UpdateWebSettingsOptions) error {
	form := make(url.Values)
	if opts.Username != "" {
		form.Add("username", opts.Username)
	}
	if opts.Password != "" {
		form.Add("password", opts.Password)
	}
	form.Add("port", "SAME")
	return c.doFormPost(ctx, "/settings/web", form, true, nil)
}

type UpdatePasswordPolicyOptions struct {
	MinLength        int
	EnforceUppercase bool
	EnforceLowercase bool
	EnforceDigits    bool
	EnforceSpecial   bool
}

// UpdatePasswordPolicy sets the password policy. Every rule is sent explicitly,
// so the result does not depend on the server's defaults.
func (c *Controller) UpdatePasswordPolicy(ctx context.Context, opts *UpdatePasswordPolicyOptions) error {
	form := make(url.Values)
	form.Add("minLength", strconv.Itoa(opts.MinLength))
	form.Add("enforceUppercase", strconv.FormatBool(opts.EnforceUppercase))
	form.Add("enforceLowercase", strconv.FormatBool(opts.EnforceLowercase))
	form.Add("enforceDigits", strconv.FormatBool(opts.EnforceDigits))
	form.Add("enforceSpecialChars", strconv.FormatBool(opts.EnforceSpecial))
	return c.doFormPost(ctx, "/settings/passwordPolicy", form, true, nil)
}

// SetLegacyPasswordPolicy applies the pre-8.6 default password policy.
func (c *Controller) SetLegacyPasswordPolicy(ctx context.Context) error {
	return c.UpdatePasswordPolicy(ctx, &UpdatePasswordPolicyOptions{
		MinLength: 6,
	})
}

type SetupAnalyticsOptions struct {
	BlobStorageRegion         string
	BlobStoragePrefix         string
	BlobStorageBucket         string
	BlobStorageScheme         string
	BlobStorageEndpoint       string
	BlobStorageAnonymousAuth  bool
	BlobStorageForcePathStyle bool
}

func (c *Controller) SetupAnalytics(ctx context.Context, opts *SetupAnalyticsOptions) error {
	if opts.BlobStorageBucket == "" &&
		opts.BlobStoragePrefix == "" &&
		opts.BlobStorageRegion == "" &&
		opts.BlobStorageScheme == "" &&
		opts.BlobStorageEndpoint == "" &&
		!opts.BlobStorageAnonymousAuth &&
		!opts.BlobStorageForcePathStyle {
		return nil
	}

	form := make(url.Values)
	// if any are specified, all must be specified
	form.Add("blobStorageRegion", opts.BlobStorageRegion)
	form.Add("blobStoragePrefix", opts.BlobStoragePrefix)
	form.Add("blobStorageBucket", opts.BlobStorageBucket)
	form.Add("blobStorageScheme", opts.BlobStorageScheme)
	form.Add("blobStorageEndpoint", opts.BlobStorageEndpoint)
	if opts.BlobStorageAnonymousAuth {
		form.Add("blobStorageAnonymousAuth", "true")
	}
	if opts.BlobStorageForcePathStyle {
		form.Add("blobStorageForcePathStyle", "true")
	}
	return c.doFormPost(ctx, "/settings/analytics", form, true, nil)
}

type SetupServicesOptions struct {
	Services []string
}

func (c *Controller) SetupServices(ctx context.Context, opts *SetupServicesOptions) error {
	form := make(url.Values)
	if len(opts.Services) > 0 {
		form.Add("services", strings.Join(opts.Services, ","))
	}
	return c.doFormPost(ctx, "/node/controller/setupServices", form, true, nil)
}

type RenameServerGroupOptions struct {
	GroupUUID string
	Name      string
}

func (c *Controller) RenameServerGroup(ctx context.Context, opts *RenameServerGroupOptions) error {
	form := make(url.Values)
	form.Add("name", opts.Name)
	return c.doFormPut(ctx, fmt.Sprintf("/pools/default/serverGroups/%s", opts.GroupUUID), form, true, nil)
}

type AddNodeOptions struct {
	ServerGroup string

	Address  string
	Services []string
	Username string
	Password string
}

type serverGroup struct {
	Name       string `json:"name"`
	AddNodeURI string `json:"addNodeURI"`
}

func (c *Controller) getServerGroups(ctx context.Context) ([]serverGroup, error) {
	var resp struct {
		Groups []serverGroup `json:"groups"`
	}
	err := c.doGet(ctx, "/pools/default/serverGroups", &resp)
	if err != nil {
		return nil, err
	}

	return resp.Groups, nil
}

func (c *Controller) waitForServerGroup(ctx context.Context, groupName string) (*serverGroup, error) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		groups, err := c.getServerGroups(ctx)
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			if group.Name == groupName {
				return &group, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Controller) addServerGroup(ctx context.Context, groupName string) (*serverGroup, error) {
	form := make(url.Values)
	form.Add("name", groupName)

	err := c.doFormPost(ctx, "/pools/default/serverGroups", form, true, nil)
	if err != nil {
		return nil, err
	}

	return c.waitForServerGroup(ctx, groupName)
}

func (c *Controller) getAddNodePath(ctx context.Context, groupName string) (string, error) {
	if groupName == "" {
		return "/pools/default/serverGroups/0/addNode", nil
	}

	groups, err := c.getServerGroups(ctx)
	if err != nil {
		return "", err
	}
	for _, group := range groups {
		if group.Name == groupName {
			return group.AddNodeURI, nil
		}
	}

	group, err := c.addServerGroup(ctx, groupName)
	if err != nil {
		return "", err
	}

	return group.AddNodeURI, nil
}

func (c *Controller) AddNode(ctx context.Context, opts *AddNodeOptions) error {
	form := make(url.Values)
	form.Add("hostname", opts.Address)
	form.Add("services", strings.Join(opts.Services, ","))
	form.Add("user", opts.Username)
	form.Add("password", opts.Password)

	path, err := c.getAddNodePath(ctx, opts.ServerGroup)
	if err != nil {
		return err
	}

	encodedData := form.Encode()
	return c.doRetriableReqWithPolicy(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+path, strings.NewReader(encodedData))
		if err != nil {
			return nil, err
		}

		req.Header.Add("Content-Type", "application/x-www-form-urlencoded")

		return req, nil
	}, 10, shouldRetryAddNode, nil)
}

type LocalInfo struct {
	Status   string
	OTPNode  string
	Services []string

	// these are technically not specific to the node, but it's useful
	// to fetch it concurrently with the node info
	ClusterNeedsRebalance bool
}

func (c *Controller) GetLocalInfo(ctx context.Context) (*LocalInfo, error) {
	var resp struct {
		ServicesNeedRebalance []struct{} `json:"servicesNeedRebalance"`
		Nodes                 []struct {
			ThisNode bool     `json:"thisNode"`
			Status   string   `json:"status"`
			OTPNode  string   `json:"otpNode"`
			Services []string `json:"services"`
		} `json:"nodes"`
	}
	err := c.doGet(ctx, "/pools/default", &resp)
	if err != nil {
		return nil, err
	}

	for _, node := range resp.Nodes {
		if node.ThisNode {
			return &LocalInfo{
				Status:                node.Status,
				OTPNode:               node.OTPNode,
				Services:              node.Services,
				ClusterNeedsRebalance: len(resp.ServicesNeedRebalance) > 0,
			}, nil
		}
	}

	return nil, errors.New("no node was marked as this node")
}

type TerseClusterInfo struct {
	ClusterUUID          string
	Orchestrator         string
	IsBalanced           bool
	ClusterCompatVersion string
}

func (c *Controller) GetTerseClusterInfo(ctx context.Context) (*TerseClusterInfo, error) {
	var resp struct {
		ClusterUUID          string `json:"clusterUUID"`
		Orchestrator         string `json:"orchestrator"`
		IsBalanced           bool   `json:"isBalanced"`
		ClusterCompatVersion string `json:"clusterCompatVersion"`
	}
	err := c.doGet(ctx, "/pools/default/terseClusterInfo", &resp)
	if err != nil {
		return nil, err
	}

	return &TerseClusterInfo{
		ClusterUUID:          resp.ClusterUUID,
		Orchestrator:         resp.Orchestrator,
		IsBalanced:           resp.IsBalanced,
		ClusterCompatVersion: resp.ClusterCompatVersion,
	}, nil
}

func (c *Controller) ListNodeOTPs(ctx context.Context) ([]string, error) {
	var resp struct {
		Nodes []struct {
			OTPNode string `json:"otpNode"`
		} `json:"nodes"`
	}
	err := c.doGet(ctx, "/pools/default", &resp)
	if err != nil {
		return nil, err
	}

	nodeOtps := make([]string, len(resp.Nodes))
	for nodeIdx, node := range resp.Nodes {
		nodeOtps[nodeIdx] = node.OTPNode
	}

	return nodeOtps, nil
}

type BeginRebalanceOptions struct {
	KnownNodeOTPs   []string
	EjectedNodeOTPs []string
}

func (c *Controller) BeginRebalance(ctx context.Context, opts *BeginRebalanceOptions) error {
	form := make(url.Values)
	form.Add("knownNodes", strings.Join(opts.KnownNodeOTPs, ","))
	form.Add("ejectedNodes", strings.Join(opts.EjectedNodeOTPs, ","))

	return c.doFormPost(ctx, "/controller/rebalance", form, true, nil)
}

type BeginLogsCollectionOptions struct {
	Nodes             []string `url:"nodes,comma"`
	LogRedactionLevel string   `url:"logRedactionLevel"`
}

func (c *Controller) BeginLogsCollection(ctx context.Context, opts *BeginLogsCollectionOptions) error {
	form, err := query.Values(opts)
	if err != nil {
		return errors.Wrap(err, "failed to encode form values")
	}
	return c.doFormPost(ctx, "/controller/startLogsCollection", form, true, nil)
}

type Task interface {
	GetStatus() string
	GetType() string
}

type GenericTask struct {
	Status string
	Type   string
}

func (t GenericTask) GetStatus() string { return t.Status }
func (t GenericTask) GetType() string   { return t.Type }

type CollectLogsTask struct {
	GenericTask
	PerNode map[string]CollectLogsTask_PerNode
}

type CollectLogsTask_PerNode struct {
	Status string
	Path   string
}

func (c *Controller) ListTasks(ctx context.Context) ([]Task, error) {
	type genericTaskJson struct {
		Status string `json:"status"`
		Type   string `json:"type"`
	}
	type clusterLogsCollectionTaskJson struct {
		genericTaskJson
		Node    string `json:"node"`
		PerNode map[string]struct {
			Status string `json:"status"`
			Path   string `json:"path"`
		} `json:"perNode"`
		Progress                 int    `json:"progress"`
		Ts                       string `json:"ts"`
		RecommendedRefreshPeriod int    `json:"recommendedRefreshPeriod"`
		CancelURI                string `json:"cancelURI"`
	}

	var resp []json.RawMessage
	err := c.doGet(ctx, "/pools/default/tasks", &resp)
	if err != nil {
		return nil, err
	}

	tasks := make([]Task, len(resp))
	for taskIdx, taskJson := range resp {
		var baseTask genericTaskJson
		err := json.Unmarshal(taskJson, &baseTask)
		if err != nil {
			return nil, errors.Wrap(err, "failed to unmarshal task")
		}

		var outTask Task
		if baseTask.Type == "clusterLogsCollection" {
			var task clusterLogsCollectionTaskJson
			err := json.Unmarshal(taskJson, &task)
			if err != nil {
				return nil, errors.Wrap(err, "failed to unmarshal clusterLogsCollection task")
			}

			perNode := make(map[string]CollectLogsTask_PerNode)
			for nodeId, nodeInfo := range task.PerNode {
				perNode[nodeId] = CollectLogsTask_PerNode{
					Status: nodeInfo.Status,
					Path:   nodeInfo.Path,
				}
			}

			outTask = CollectLogsTask{
				GenericTask: GenericTask(task.genericTaskJson),
				PerNode:     perNode,
			}
		} else {
			outTask = GenericTask(baseTask)
		}

		tasks[taskIdx] = outTask
	}

	return tasks, nil
}

type ListUsersRequest struct {
	Order    string `url:"order"`
	PageSize int    `url:"pageSize"`
	SortBy   string `url:"sortBy"`
}

type ListUsersResponse struct {
	Total int `json:"total"`
	// links
	// skipped
	Users []ListUsersResponse_User `json:"users"`
}

type ListUsersResponse_User struct {
	ID     string                        `json:"id"`
	Domain string                        `json:"domain"`
	Roles  []ListUsersResponse_User_Role `json:"roles"`
	// groups
	// external_groups
	Name               string `json:"name"`
	Uuid               string `json:"uuid"`
	PasswordChangeDate string `json:"password_change_date"`
}

type ListUsersResponse_User_Role struct {
	Role           string                               `json:"role"`
	BucketName     string                               `json:"bucket_name"`
	ScopeName      string                               `json:"scope_name"`
	CollectionName string                               `json:"collection_name"`
	Origins        []ListUsersResponse_User_Role_Origin `json:"origins"`
}

type ListUsersResponse_User_Role_Origin struct {
	Type string `json:"type"`
}

func (c *Controller) ListUsers(ctx context.Context, req *ListUsersRequest) (*ListUsersResponse, error) {
	resp := &ListUsersResponse{}

	form, err := query.Values(req)
	if err != nil {
		return nil, errors.Wrap(err, "failed to encode query parameters")
	}
	path := fmt.Sprintf("/settings/rbac/users?%s", form.Encode())
	err = c.doGet(ctx, path, &resp)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

type CreateUserRequest struct {
	Roles    []string `url:"roles,comma"`
	Name     string   `url:"name"`
	Groups   []string `url:"groups,comma"`
	Password string   `url:"password"`
}

func (c *Controller) CreateUser(ctx context.Context, username string, req *CreateUserRequest) error {
	form, err := query.Values(req)
	if err != nil {
		return errors.Wrap(err, "failed to encode form values")
	}
	path := fmt.Sprintf("/settings/rbac/users/local/%s", username)
	err = c.doFormPut(ctx, path, form, true, nil)
	if err != nil {
		return err
	}

	return nil
}

func (c *Controller) DeleteUser(ctx context.Context, username string) error {
	path := fmt.Sprintf("/settings/rbac/users/local/%s", username)
	err := c.doDelete(ctx, path, nil)
	if err != nil {
		return err
	}

	return nil
}

type ListBucketsResponse_Bucket struct {
	Name string `json:"name"`
}

func (c *Controller) ListBuckets(ctx context.Context) ([]ListBucketsResponse_Bucket, error) {
	var resp []ListBucketsResponse_Bucket

	path := "/pools/default/buckets"
	err := c.doGet(ctx, path, &resp)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

type CreateBucketRequest struct {
	Name                   string `url:"name"`
	BucketType             string `url:"bucketType"`
	StorageBackend         string `url:"storageBackend"`
	AutoCompactionDefined  bool   `url:"autoCompactionDefined"`
	EvictionPolicy         string `url:"evictionPolicy"`
	ThreadsNumber          int    `url:"threadsNumber"`
	ReplicaNumber          int    `url:"replicaNumber"`
	DurabilityMinLevel     string `url:"durabilityMinLevel"`
	CompressionMode        string `url:"compressionMode"`
	MaxTTL                 int    `url:"maxTTL"`
	ReplicaIndex           int    `url:"replicaIndex"`
	ConflictResolutionType string `url:"conflictResolutionType"`
	RamQuotaMB             int    `url:"ramQuotaMB"`
	FlushEnabled           bool   `url:"flushEnabled,int"`
}

func (c *Controller) CreateBucket(ctx context.Context, req *CreateBucketRequest) error {
	form, err := query.Values(req)
	if err != nil {
		return errors.Wrap(err, "failed to encode form values")
	}
	path := "/pools/default/buckets"
	err = c.doFormPost(ctx, path, form, true, nil)
	if err != nil {
		return err
	}

	return nil
}

func (c *Controller) DeleteBucket(ctx context.Context, bucketName string) error {
	path := fmt.Sprintf("/pools/default/buckets/%s", bucketName)
	err := c.doDelete(ctx, path, nil)
	if err != nil {
		return err
	}

	return nil
}

func (c *Controller) LoadSampleBucket(ctx context.Context, bucketName string) error {
	samples := []string{
		bucketName,
	}

	path := "/sampleBuckets/install"
	err := c.doJsonPost(ctx, path, samples, true, nil)
	if err != nil {
		return err
	}

	return nil
}

func (c *Controller) LoadAnalyticsSampleBucket(ctx context.Context, bucketName string) error {
	// Using the Analytics endpoint on port 8095
	analyticsEndpoint := strings.Replace(c.Endpoint, ":8091", ":8095", 1)

	// Format: http://<IP>:8095/api/v1/samples?sampleName=travel-sample
	path := fmt.Sprintf("/api/v1/samples?sampleName=%s", bucketName)
	fullURL := analyticsEndpoint + path

	maxRetries := 10
	return c.doRetriableReq(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Add("Content-Type", "application/json")
		return req, nil
	}, maxRetries, nil)
}

type GetCertificateResponse []byte

func (c *Controller) GetCertificate(ctx context.Context) (*GetCertificateResponse, error) {
	resp := []byte{}

	path := "/pools/default/certificate"
	err := c.doGet(ctx, path, &resp)
	if err != nil {
		return nil, err
	}

	respr := GetCertificateResponse(resp)
	return &respr, nil
}

type GetTrustedCAsResponse []GetTrustedCAsResponse_Certificate

type GetTrustedCAsResponse_Certificate struct {
	ID        int    `json:"id"`
	Subject   string `json:"subject"`
	NotBefore string `json:"notBefore"`
	NotAfter  string `json:"notAfter"`
	Pem       string `json:"pem"`
}

func (c *Controller) GetTrustedCAs(ctx context.Context) (*GetTrustedCAsResponse, error) {
	resp := &GetTrustedCAsResponse{}

	path := "/pools/default/trustedCAs"
	err := c.doGet(ctx, path, &resp)
	if err != nil {
		return nil, err
	}

	return resp, nil
}

type LoadTrustedCAsOptions struct {
}

func (c *Controller) LoadTrustedCAs(ctx context.Context, opts *LoadTrustedCAsOptions) error {
	return c.doFormPost(ctx, "/node/controller/loadTrustedCAs", nil, true, nil)
}

type ReloadCertificateOptions struct {
}

func (c *Controller) ReloadCertificate(ctx context.Context, opts *ReloadCertificateOptions) error {
	return c.doFormPost(ctx, "/node/controller/reloadCertificate", nil, true, nil)
}

type DeleteTrustedCAOptions struct {
	ID int `json:""`
}

func (c *Controller) DeleteTrustedCA(ctx context.Context, opts *DeleteTrustedCAOptions) error {
	return c.doDelete(ctx, fmt.Sprintf("/pools/default/trustedCAs/%d", opts.ID), nil)
}

type HardFailOverOptions struct {
	NodeOTPs    []string
	AllowUnsafe bool
}

func (c *Controller) HardFailOver(ctx context.Context, opts *HardFailOverOptions) error {
	form := make(url.Values)
	form.Add("otpNode", strings.Join(opts.NodeOTPs, ","))
	if opts.AllowUnsafe {
		form.Add("allowUnsafe", strconv.FormatBool(opts.AllowUnsafe))
	}

	return c.doFormPost(ctx, "/controller/failOver", form, true, nil)
}

func (c *Controller) GracefulFailOver(ctx context.Context, nodeOTPs []string) error {
	form := make(url.Values)
	form.Add("otpNode", strings.Join(nodeOTPs, ","))
	return c.doFormPost(ctx, "/controller/startGracefulFailover", form, true, nil)
}

type FailOverRecoveryType struct {
	NodeOTPs     []string
	RecoveryType string
}

func (c *Controller) SetRecovery(ctx context.Context, opts *FailOverRecoveryType) error {
	form := make(url.Values)
	form.Add("otpNode", strings.Join(opts.NodeOTPs, ","))
	form.Add("recoveryType", opts.RecoveryType)

	return c.doFormPost(ctx, "/controller/setRecoveryType", form, true, nil)
}

type SetupClientCertAuthOptions struct {
	State    string                              `json:"state"` // "enable" or "disable"
	Prefixes []SetupClientCertAuthOptions_Prefix `json:"prefixes,omitempty"`
}

type SetupClientCertAuthOptions_Prefix struct {
	Delimiter string `json:"delimiter"`
	Prefix    string `json:"prefix"`
	Path      string `json:"path"`
}

func (c *Controller) SetupClientCertAuth(ctx context.Context, opts *SetupClientCertAuthOptions) error {
	return c.doJsonReq(ctx, "POST", "/settings/clientCertAuth", opts, true, nil)
}

type SetupJwtAuthOptions struct {
	Enabled bool                     `json:"enabled"`
	Issuers []SetupJwtOptions_Issuer `json:"issuers,omitempty"`
}

type SetupJwtOptions_Issuer struct {
	Name                 string   `json:"name"`
	SigningAlgorithm     string   `json:"signingAlgorithm"`
	AudClaim             string   `json:"audClaim"`
	AudienceHandling     string   `json:"audienceHandling"`
	Audiences            []string `json:"audiences"`
	SubClaim             string   `json:"subClaim"`
	RolesClaim           string   `json:"rolesClaim"`
	RolesMaps            []string `json:"rolesMaps,omitempty"`
	PublicKeySource      string   `json:"publicKeySource"`
	PublicKey            string   `json:"publicKey,omitempty"`
	JwksUri              string   `json:"jwksUri,omitempty"`
	JwksUriTlsVerifyPeer bool     `json:"jwksUriTlsVerifyPeer,omitempty"`
	JitProvisioning      bool     `json:"jitProvisioning,omitempty"`
}

func (c *Controller) SetupJwtAuth(ctx context.Context, opts *SetupJwtAuthOptions) error {
	return c.doJsonReq(ctx, "PUT", "/settings/jwt", opts, true, nil)
}

type AppTelemetryOptions struct {
	Enabled bool
}

func (c *Controller) SetAppTelemetry(ctx context.Context, opts *AppTelemetryOptions) error {
	form := make(url.Values)
	enabled := false
	if opts != nil {
		enabled = opts.Enabled
	}
	form.Add("enabled", strconv.FormatBool(enabled))
	return c.doFormPost(ctx, "/settings/appTelemetry", form, true, nil)
}

type SetAutoFailoverOptions struct {
	Enabled bool
	Timeout int
}

func (c *Controller) SetAutoFailover(ctx context.Context, opts *SetAutoFailoverOptions) error {
	form := make(url.Values)
	form.Add("enabled", strconv.FormatBool(opts.Enabled))
	if opts.Timeout > 0 {
		form.Add("timeout", strconv.Itoa(opts.Timeout))
	}
	return c.doFormPost(ctx, "/settings/autoFailover", form, true, nil)
}

func (c *Controller) GetMetrics(ctx context.Context) (string, error) {
	var resp []byte
	err := c.doGet(ctx, "/metrics", &resp)
	if err != nil {
		return "", err
	}
	return string(resp), nil
}
