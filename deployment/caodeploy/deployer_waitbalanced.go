package caodeploy

import (
	"context"
	"crypto/tls"
	"net/http"
	"time"

	"github.com/couchbase/gocbcorex/cbmgmtx"
	"github.com/couchbaselabs/cbdinocluster/clusterdef"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

// How long to keep trying to reach ns_server before giving up on this check.
const serverBalancedUnreachableGiveUp = 2 * time.Minute

// How long to wait for ns_server to report the new topology as balanced.
const serverBalancedMaxWait = 20 * time.Minute

func expectedClusterSize(def *clusterdef.Cluster) int {
	size := 0
	for _, nodeGrp := range def.NodeGroups {
		size += nodeGrp.Count
	}
	return size
}

// waitServerBalanced waits until ns_server itself reports the cluster at its new
// size, with every node active and the cluster balanced.
//
// The operator's conditions alone aren't enough after a scale-up: once the new
// node has joined, the CouchbaseCluster can report Available and Balanced at the
// new size for a minute or more before the operator starts rebalancing the node
// in, so a modify would return before the rebalance has even begun. A node added
// but not yet rebalanced in shows in ns_server as not active, which this catches.
//
// This is best-effort: if ns_server can't be reached (e.g. no management ingress),
// it logs a warning and returns, leaving the operator conditions as the only check.
func (d *Deployer) waitServerBalanced(ctx context.Context, clusterID string, expectedSize int) error {
	mgmt, err := d.getMgmtx(ctx, clusterID)
	if err != nil {
		d.logger.Warn("cannot reach ns_server, skipping balanced check", zap.Error(err))
		return nil
	}

	// This only reads cluster status, and route-mode ingress uses a self-signed cert.
	mgmt.Transport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}

	d.logger.Info("waiting for ns_server to report the cluster balanced",
		zap.Int("expectedSize", expectedSize))

	startTime := time.Now()
	lastSuccess := time.Time{}
	lastLog := time.Time{}
	for {
		balanced, activeNodes, totalNodes, err := getServerBalanceState(ctx, mgmt)
		if err != nil {
			if lastSuccess.IsZero() && time.Since(startTime) > serverBalancedUnreachableGiveUp {
				d.logger.Warn("could not reach ns_server, skipping balanced check", zap.Error(err))
				return nil
			}
			d.logger.Debug("failed to read ns_server balance state", zap.Error(err))
		} else {
			lastSuccess = time.Now()

			if balanced && activeNodes == expectedSize && totalNodes == expectedSize {
				d.logger.Info("ns_server reports the cluster balanced")
				return nil
			}

			if time.Since(lastLog) > 15*time.Second {
				d.logger.Info("ns_server does not yet report the cluster balanced",
					zap.Bool("balanced", balanced),
					zap.Int("activeNodes", activeNodes),
					zap.Int("totalNodes", totalNodes),
					zap.Int("expectedSize", expectedSize))
				lastLog = time.Now()
			}
		}

		if time.Since(startTime) > serverBalancedMaxWait {
			return errors.New("timed out waiting for ns_server to report the cluster balanced")
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func getServerBalanceState(ctx context.Context, mgmt *cbmgmtx.Management) (bool, int, int, error) {
	terseInfo, err := mgmt.GetTerseClusterInfo(ctx, &cbmgmtx.GetTerseClusterConfigOptions{})
	if err != nil {
		return false, 0, 0, errors.Wrap(err, "failed to get terse cluster info")
	}

	clusterConfig, err := mgmt.GetClusterConfig(ctx, &cbmgmtx.GetClusterConfigOptions{})
	if err != nil {
		return false, 0, 0, errors.Wrap(err, "failed to get cluster config")
	}

	activeNodes := 0
	for _, node := range clusterConfig.Nodes {
		if node.ClusterMembership == "active" {
			activeNodes++
		}
	}

	return terseInfo.IsBalanced, activeNodes, len(clusterConfig.Nodes), nil
}
