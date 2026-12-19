package node

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Foxtea267/AriNode/api/panel"
	"github.com/Foxtea267/AriNode/common/task"
	"github.com/Foxtea267/AriNode/conf"
	vCore "github.com/Foxtea267/AriNode/core"
	"github.com/Foxtea267/AriNode/limiter"
	log "github.com/sirupsen/logrus"
)

type Controller struct {
	clusterEpoch              map[int]string
	clusterSent               time.Time
	pendingClusterReport      *panel.ClusterReport
	userReportMu              sync.Mutex
	pendingUserTraffic        map[int]panel.UserTraffic
	userTrafficReport         *panel.TrafficReport
	userTrafficLegacyPending  bool
	userTrafficReceiptSupport bool
	userTrafficLegacyUntil    time.Time
	clusterAlive              map[int]map[string]time.Time
	reportedOnline            map[int]bool
	reportedEpoch             map[int]string
	server                    vCore.Core
	apiClient                 *panel.Client
	machinePrimary            atomic.Bool
	configError               atomic.Bool
	tag                       string
	limiter                   *limiter.Limiter
	traffic                   map[string]int64
	userList                  []panel.UserInfo
	aliveMap                  map[int]int
	info                      *panel.NodeInfo
	pendingNode               *panel.NodeInfo
	coreAdded                 bool
	runtimeOptions            atomic.Pointer[conf.Options]
	nodeInfoMonitorPeriodic   *task.Task
	userReportPeriodic        *task.Task
	renewCertPeriodic         *task.Task
	dynamicSpeedLimitPeriodic *task.Task
	onlineIpReportPeriodic    *task.Task
	*conf.Options
}

// NewController return a Node controller with default parameters.
func NewController(server vCore.Core, api *panel.Client, config *conf.Options) *Controller {
	controller := &Controller{
		server:    server,
		Options:   config,
		apiClient: api,
	}
	return controller
}

// Start implement the Start() function of the service interface
func (c *Controller) Start() error {
	if err := c.apiClient.CheckCluster(); err != nil {
		return err
	}
	// First fetch Node Info
	var err error
	node, err := c.apiClient.GetNodeInfo()
	if err != nil {
		return fmt.Errorf("get node info error: %s", err)
	}
	if node == nil {
		return fmt.Errorf("panel returned no node config during startup")
	}
	// Update user
	c.userList, err = c.apiClient.GetUserList()
	if err != nil {
		return fmt.Errorf("get user list error: %s", err)
	}
	c.aliveMap, err = c.apiClient.GetUserAlive()
	if err != nil {
		return fmt.Errorf("failed to get user alive list: %s", err)
	}
	if len(c.Options.Name) == 0 {
		c.tag = c.buildNodeTag(node)
	} else {
		c.tag = c.Options.Name
	}

	// add limiter
	l := limiter.AddLimiter(c.tag, &c.LimitConfig, c.userList, c.aliveMap)
	// add rule limiter
	if err = l.UpdateRule(node.LimiterRules()); err != nil {
		return fmt.Errorf("update rule error: %s", err)
	}
	c.limiter = l
	l.SetAliveSnapshot(c.aliveMap, c.apiClient.AliveIPs, c.apiClient.AliveAt)
	options, material, source, err := c.prepareNodeOptions(node)
	if err != nil {
		return fmt.Errorf("prepare TLS certificate: %w", err)
	}
	// Add new tag
	err = c.server.AddNode(c.tag, node, options)
	if err != nil {
		return fmt.Errorf("add new node error: %s", err)
	}
	c.coreAdded = true
	added, err := c.server.AddUsers(&vCore.AddUsersParams{
		Tag:      c.tag,
		Users:    c.userList,
		NodeInfo: node,
	})
	if err != nil {
		return fmt.Errorf("add users error: %s", err)
	}
	log.WithField("tag", c.tag).Infof("Added %d new users", added)
	c.info = node
	c.runtimeOptions.Store(options)
	c.logCertificate(node, material, source)
	c.savePanelConfig(node)
	c.startTasks(node)
	return nil
}

// Close implement the Close() function of the service interface
func (c *Controller) Close() error {
	if c.tag != "" {
		limiter.DeleteLimiter(c.tag)
	}
	if c.nodeInfoMonitorPeriodic != nil {
		c.nodeInfoMonitorPeriodic.Close()
	}
	if c.userReportPeriodic != nil {
		c.userReportPeriodic.Close()
	}
	if c.renewCertPeriodic != nil {
		c.renewCertPeriodic.Close()
	}
	if c.dynamicSpeedLimitPeriodic != nil {
		c.dynamicSpeedLimitPeriodic.Close()
	}
	if c.onlineIpReportPeriodic != nil {
		c.onlineIpReportPeriodic.Close()
	}
	if c.coreAdded {
		err := c.server.DelNode(c.tag)
		c.coreAdded = false
		if err != nil {
			return fmt.Errorf("del node error: %s", err)
		}
	}
	return nil
}

func (c *Controller) buildNodeTag(node *panel.NodeInfo) string {
	return fmt.Sprintf("[%s]-%s:%d", panel.SafePanelAddress(c.apiClient.APIHost), node.Type, node.Id)
}
