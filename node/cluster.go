package node

import (
	"time"

	"github.com/Foxtea267/AriNode/common/sysstatus"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) reportClusterTask() error {
	// Retain the request ID for retries; native alive/status would overwrite peers.
	if c.pendingClusterReport == nil {
		// Allocate the report ID before draining counters, so an entropy failure
		// cannot discard an already-consumed traffic snapshot.
		report, err := c.apiClient.NewClusterReport(nil, nil, nil)
		if err != nil {
			log.WithError(err).Warn("Create cluster report failed")
			return nil
		}
		traffic, err := c.server.GetUserTrafficSlice(c.tag, true)
		if err != nil {
			log.WithError(err).Warn("Read cluster traffic failed")
			return nil
		}
		online, err := c.limiter.GetOnlineDevice()
		if err != nil {
			log.WithError(err).Warn("Read cluster devices failed")
			return nil
		}
		// A member snapshot replaces its previous sources. Do not keep
		// publishing closed peers for an extra 3 push intervals. The
		// plugin's member timeout covers machines that stop reporting.
		c.clusterSent = time.Now()
		c.clusterEpoch = make(map[int]string)
		c.clusterAlive = make(map[int]map[string]time.Time)
		for _, d := range c.reportableSources(*online, traffic) {
			c.clusterEpoch[d.UID] = d.Epoch
			if c.clusterAlive[d.UID] == nil {
				c.clusterAlive[d.UID] = make(map[string]time.Time)
			}
			c.clusterAlive[d.UID][d.IP] = c.clusterSent
		}
		alive := make(map[int][]string)
		for uid, peers := range c.clusterAlive {
			for peer := range peers {
				alive[uid] = append(alive[uid], peer)
			}
		}
		var status *sysstatus.Status
		if value, err := sysstatus.Read(); err == nil {
			status = &value
		}
		for _, u := range traffic {
			v := report.Traffic[u.UID]
			v[0] += u.Upload
			v[1] += u.Download
			report.Traffic[u.UID] = v
		}
		report.Alive, report.Status = alive, status
		c.pendingClusterReport = report
	}
	current := c.limiter.CurrentEpochs()
	for uid := range c.pendingClusterReport.Alive {
		if current[uid] == "" || current[uid] != c.clusterEpoch[uid] || time.Since(c.clusterSent) >= 5*time.Minute {
			delete(c.pendingClusterReport.Alive, uid)
		}
	}
	if err := c.apiClient.ReportCluster(c.pendingClusterReport); err != nil {
		log.WithError(err).WithField("tag", c.tag).Warn("Cluster report failed; retained for retry")
		return nil
	}
	c.pendingClusterReport = nil
	return nil
}
