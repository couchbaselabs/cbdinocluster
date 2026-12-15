package deployment

import (
	"context"
	"strings"
	"time"

	"github.com/couchbaselabs/cbdinocluster/clusterdef"
)

type ClusterType string

const (
	ClusterTypeUnknown  ClusterType = "unknown"
	ClusterTypeServer   ClusterType = "server"
	ClusterTypeColumnar ClusterType = "columnar"
)

type ClusterNodeInfo interface {
	GetID() string
	IsClusterNode() bool
	GetResourceID() string
	GetName() string
	GetIPAddress() string
}

type ClusterInfo interface {
	GetID() string
	GetType() ClusterType
	GetPurpose() string
	GetExpiry() time.Time
	GetState() string
	GetNodes() []ClusterNodeInfo
}

type ConnectInfo struct {
	ConnStr        string
	ConnStrTls     string
	ConnStrCb2     string
	Analytics      string
	AnalyticsTls   string
	Mgmt           string
	MgmtTls        string
	DataApiConnstr string
	DnsAName       string
	DnsSRVName     string
}

type UserInfo struct {
	Username string
	CanRead  bool
	CanWrite bool
}

type CreateUserOptions struct {
	Username string
	Password string
	CanRead  bool
	CanWrite bool
}

type ExecuteQueryOptions struct {
	Username string
	Password string
}

type BucketInfo struct {
	Name string
}

type CreateBucketOptions struct {
	Name         string
	BucketType   BucketType
	RamQuotaMB   int
	FlushEnabled bool
	NumReplicas  int
}

type ScopeInfo struct {
	Name        string
	Collections []CollectionInfo
}

type CollectionInfo struct {
	Name string
}

type Image struct {
	Source     string
	Name       string
	SourcePath string
}

type BlockNodeTrafficType string

const (
	BlockNodeTrafficClients BlockNodeTrafficType = "clients"
	BlockNodeTrafficNodes   BlockNodeTrafficType = "nodes"
	BlockNodeTrafficAll     BlockNodeTrafficType = "all"
)

type FailOverType string

const (
	HardFailOver     FailOverType = "hard"
	GracefulFailOver FailOverType = "graceful"
)

type RecoveryType string

const (
	FullRecovery  RecoveryType = "full"
	DeltaRecovery RecoveryType = "delta"
)

// FilterClustersByPrefix keeps the clusters whose ID starts with idPrefix. An empty prefix keeps all.
func FilterClustersByPrefix(clusters []ClusterInfo, idPrefix string) []ClusterInfo {
	if idPrefix == "" {
		return clusters
	}

	var out []ClusterInfo
	for _, cluster := range clusters {
		if strings.HasPrefix(cluster.GetID(), idPrefix) {
			out = append(out, cluster)
		}
	}

	return out
}

type Deployer interface {
	ListClusters(ctx context.Context) ([]ClusterInfo, error)
	// FindClusters returns the clusters whose ID starts with idPrefix, without
	// listing everything the deployer owns where it can avoid it.
	FindClusters(ctx context.Context, idPrefix string) ([]ClusterInfo, error)
	NewCluster(ctx context.Context, def *clusterdef.Cluster) (ClusterInfo, error)
	GetDefinition(ctx context.Context, clusterID string) (*clusterdef.Cluster, error)
	UpdateClusterExpiry(ctx context.Context, clusterID string, newExpiryTime time.Time) error
	ModifyCluster(ctx context.Context, clusterID string, def *clusterdef.Cluster) error
	UpgradeCluster(ctx context.Context, clusterID string, CurrentImages string, NewImage string) error
	AddNode(ctx context.Context, clusterID string) (string, error)
	RemoveNode(ctx context.Context, clusterID string, nodeID string) error
	FailOverNode(ctx context.Context, clusterID string, nodeID string, failOverType FailOverType, allowUnsafe bool) error
	SetNodeRecovery(ctx context.Context, clusterID string, nodeID string, recoveryType RecoveryType) error
	RebalanceCluster(ctx context.Context, clusterID string, nodesToEject []string, wait bool) error
	RemoveCluster(ctx context.Context, clusterID string) error
	RemoveAll(ctx context.Context) error
	Cleanup(ctx context.Context) error
	GetConnectInfo(ctx context.Context, clusterID string) (*ConnectInfo, error)
	ListUsers(ctx context.Context, clusterID string) ([]UserInfo, error)
	CreateUser(ctx context.Context, clusterID string, opts *CreateUserOptions) error
	DeleteUser(ctx context.Context, clusterID string, username string) error
	ListBuckets(ctx context.Context, clusterID string) ([]BucketInfo, error)
	CreateBucket(ctx context.Context, clusterID string, opts *CreateBucketOptions) error
	DeleteBucket(ctx context.Context, clusterID string, bucketName string) error
	LoadSampleBucket(ctx context.Context, clusterID string, bucketName string) error
	GetCertificate(ctx context.Context, clusterID string) (string, error)
	GetGatewayCertificate(ctx context.Context, clusterID string) (string, error)
	GetMetrics(ctx context.Context, clusterID string) (string, error)
	ExecuteQuery(ctx context.Context, clusterID string, query string, opts *ExecuteQueryOptions) (string, error)
	ListCollections(ctx context.Context, clusterID string, bucketName string) ([]ScopeInfo, error)
	CreateScope(ctx context.Context, clusterID string, bucketName, scopeName string) error
	CreateCollection(ctx context.Context, clusterID string, bucketName, scopeName, collectionName string) error
	DeleteScope(ctx context.Context, clusterID string, bucketName, scopeName string) error
	DeleteCollection(ctx context.Context, clusterID string, bucketName, scopeName, collectionName string) error
	BlockNodeTraffic(ctx context.Context, clusterID string, nodeIDs []string, trafficType BlockNodeTrafficType, rejectType string) error
	AllowNodeTraffic(ctx context.Context, clusterID string, nodeIDs []string) error
	PartitionNodeTraffic(ctx context.Context, clusterID string, nodeIDs []string, rejectType string) error
	CollectLogs(ctx context.Context, clusterID string, destPath string) ([]string, error)
	ListImages(ctx context.Context) ([]Image, error)
	SearchImages(ctx context.Context, version string) ([]Image, error)
	PauseNode(ctx context.Context, clusterID string, nodeIDs []string) error
	UnpauseNode(ctx context.Context, clusterID string, nodeIDs []string) error
	RedeployCluster(ctx context.Context, clusterID string) error
	CreateCapellaLink(ctx context.Context, columnarID, linkName, clusterId, directID string) error
	CreateS3Link(ctx context.Context, columnarID, linkName, region, endpoint, accessKey, secretKey string) error
	DropLink(ctx context.Context, columnarID, linkName string) error
	EnableDataApi(ctx context.Context, clusterID string) error
	KillCouchbase(ctx context.Context, clusterID string, nodes []string) error
	SetAutoFailover(ctx context.Context, clusterID string, enabled bool, timeout int) error
}

// PurposeMatches reports if a cluster purpose falls in the purpose scope. The
// purpose must equal the scope or start with the scope followed by a dash, so
// "alice" takes "alice-run1" but not "alicebob". An empty scope matches every
// cluster.
func PurposeMatches(clusterPurpose, scope string) bool {
	if scope == "" {
		return true
	}
	return clusterPurpose == scope || strings.HasPrefix(clusterPurpose, scope+"-")
}

// RemoveAllOptions narrows what a scoped remove-all removes. The zero value
// matches every cluster and performs the removal.
type RemoveAllOptions struct {
	// Purpose keeps only the clusters that match it, see PurposeMatches.
	Purpose string
	// DryRun logs what would be removed and removes nothing.
	DryRun bool
}

// ScopedRemoveAller is the optional interface of deployers that can restrict
// remove-all. A deployer without it is skipped when a scope is requested, so
// the removal never grows past what the user asked for.
type ScopedRemoveAller interface {
	RemoveAllScoped(ctx context.Context, opts RemoveAllOptions) error
}

// CleanupOptions narrows what a scoped cleanup removes. The zero value acts
// like Cleanup.
type CleanupOptions struct {
	// Purpose keeps only the expired clusters that match it, see PurposeMatches.
	Purpose string
	// DryRun logs what would be removed and removes nothing.
	DryRun bool
}

// ScopedCleaner is the optional interface of cleaners that can restrict a
// cleanup or run it as a dry run. A cleaner without it is skipped when an
// option is set.
type ScopedCleaner interface {
	CleanupScoped(ctx context.Context, opts CleanupOptions) error
}
