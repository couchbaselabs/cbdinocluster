package dockerdeploy

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNodeInfoFromOtpHost(t *testing.T) {
	node1 := &nodeInfo{NodeID: "n1", Type: "server-node", IPAddress: "172.17.0.2"}
	node2 := &nodeInfo{NodeID: "n2", Type: "server-node", IPAddress: "172.17.0.3"}
	lb := &nodeInfo{NodeID: "lb", Type: "nginx", IPAddress: "172.17.0.4"}

	testCases := []struct {
		name     string
		nodes    []*nodeInfo
		host     string
		expected *nodeInfo
	}{
		{name: "ip match", nodes: []*nodeInfo{node1, node2}, host: "172.17.0.3", expected: node2},
		{name: "default name single node", nodes: []*nodeInfo{node1, lb}, host: "cb.local", expected: node1},
		{name: "unknown host multiple nodes", nodes: []*nodeInfo{node1, node2}, host: "cb.local", expected: nil},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, nodeInfoFromOtpHost(tc.nodes, tc.host))
		})
	}
}
