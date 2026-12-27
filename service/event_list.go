package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// Event 集群事件列表服务（只读；与 service/event.go 的 OOM 监听器无关）
var Event event

type event struct{}

// EventItem 精简后的事件信息，供前端事件流展示
type EventItem struct {
	Type          string `json:"type"`   // Normal / Warning
	Reason        string `json:"reason"` // 如 Scheduled / BackOff
	Message       string `json:"message"`
	Namespace     string `json:"namespace"`
	Object        string `json:"object"` // Kind/Name，如 Pod/foo-xxx
	Count         int32  `json:"count"`
	LastTimestamp string `json:"lastTimestamp"`
}

// EventsResp 事件列表响应
type EventsResp struct {
	Items []EventItem `json:"items"`
	Total int         `json:"total"`
}

// EventListFilter 事件列表查询条件（支持单/多命名空间、事件类型与关联对象过滤）。
type EventListFilter struct {
	Namespace          string
	AllowedNamespaces  []string
	Type               string
	InvolvedObjectKind string
	InvolvedObjectName string
	Limit              int
}

type eventSortItem struct {
	item EventItem
	ts   time.Time
}

// GetEvents 获取事件列表，按最近发生时间倒序，limit<=0 时默认返回 50 条
func (e *event) GetEvents(client *kubernetes.Clientset, namespace string, limit int) (*EventsResp, error) {
	if client == nil {
		return nil, errors.New("集群客户端为空")
	}
	ctx, cancel := ContextHelper.WithDefaultTimeout()
	defer cancel()
	return e.GetEventsContext(ctx, client, namespace, limit)
}

// GetEventsContext 在调用方提供的上下文边界内获取事件列表
func (e *event) GetEventsContext(ctx context.Context, client kubernetes.Interface, namespace string, limit int) (*EventsResp, error) {
	return e.GetEventsWithFilter(ctx, client, EventListFilter{
		Namespace: namespace,
		Limit:     limit,
	})
}

// GetEventsWithFilter 获取事件列表：当集群 InformerEvents 已同步时直接读本地 Lister，否则回落至 apiserver List。
func (e *event) GetEventsWithFilter(ctx context.Context, client kubernetes.Interface, filter EventListFilter) (*EventsResp, error) {
	if client == nil {
		return nil, errors.New("集群客户端为空")
	}
	if cs, ok := client.(*kubernetes.Clientset); ok && cs == nil {
		return nil, errors.New("集群客户端为空")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = ContextHelper.WithDefaultTimeout()
		defer cancel()
	} else if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = ContextHelper.FromParent(ctx, DefaultTimeout)
		defer cancel()
	}

	filter.Namespace = strings.TrimSpace(filter.Namespace)
	filter.Type = strings.TrimSpace(filter.Type)
	filter.InvolvedObjectKind = strings.TrimSpace(filter.InvolvedObjectKind)
	filter.InvolvedObjectName = strings.TrimSpace(filter.InvolvedObjectName)

	// 优先从已同步的 Events Informer Lister 读取
	clusterName := resolveClusterNameFromClient(client)
	if clusterName != "" && InformerMgr.IsResourceSynced(clusterName, InformerEvents) {
		if listers, lErr := InformerMgr.GetListers(clusterName); lErr == nil && listers != nil && listers.Events != nil {
			var (
				evPtrs []*corev1.Event
				err    error
			)
			switch {
			case filter.Namespace != "":
				evPtrs, err = listers.Events.Events(filter.Namespace).List(labels.Everything())
			case len(filter.AllowedNamespaces) == 1:
				evPtrs, err = listers.Events.Events(strings.TrimSpace(filter.AllowedNamespaces[0])).List(labels.Everything())
			default:
				evPtrs, err = listers.Events.List(labels.Everything())
			}
			if err == nil {
				return buildEventsRespFromPtrs(evPtrs, filter), nil
			}
			logger.Warn(fmt.Sprintf("从 Events Lister 获取事件失败，回退到 API: %v", err))
		}
	}

	// 回退到直接 apiserver 调用
	var rawEvents []*corev1.Event
	if filter.Namespace == "" && len(filter.AllowedNamespaces) > 1 {
		seenNS := make(map[string]struct{}, len(filter.AllowedNamespaces))
		for _, ns := range filter.AllowedNamespaces {
			ns = strings.TrimSpace(ns)
			if ns == "" {
				continue
			}
			if _, ok := seenNS[ns]; ok {
				continue
			}
			seenNS[ns] = struct{}{}
			list, err := client.CoreV1().Events(ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				logger.Error(errors.New("获取事件列表失败, " + err.Error()))
				return nil, errors.New("获取事件列表失败, " + err.Error())
			}
			for i := range list.Items {
				ev := list.Items[i]
				rawEvents = append(rawEvents, &ev)
			}
		}
	} else {
		queryNS := filter.Namespace
		if queryNS == "" && len(filter.AllowedNamespaces) == 1 {
			queryNS = strings.TrimSpace(filter.AllowedNamespaces[0])
		}
		eventList, err := client.CoreV1().Events(queryNS).List(ctx, metav1.ListOptions{})
		if err != nil {
			logger.Error(errors.New("获取事件列表失败, " + err.Error()))
			return nil, errors.New("获取事件列表失败, " + err.Error())
		}
		rawEvents = make([]*corev1.Event, 0, len(eventList.Items))
		for i := range eventList.Items {
			ev := eventList.Items[i]
			rawEvents = append(rawEvents, &ev)
		}
	}

	return buildEventsRespFromPtrs(rawEvents, filter), nil
}

func buildEventsRespFromPtrs(events []*corev1.Event, filter EventListFilter) *EventsResp {
	var allowedSet map[string]struct{}
	if len(filter.AllowedNamespaces) > 0 {
		allowedSet = make(map[string]struct{}, len(filter.AllowedNamespaces))
		for _, ns := range filter.AllowedNamespaces {
			if trimmed := strings.TrimSpace(ns); trimmed != "" {
				allowedSet[trimmed] = struct{}{}
			}
		}
	}

	sortable := make([]eventSortItem, 0, len(events))
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if filter.Namespace != "" && ev.Namespace != filter.Namespace {
			continue
		}
		if allowedSet != nil {
			if _, ok := allowedSet[ev.Namespace]; !ok {
				continue
			}
		}
		if filter.Type != "" && !strings.EqualFold(ev.Type, filter.Type) {
			continue
		}
		if filter.InvolvedObjectKind != "" && !strings.EqualFold(ev.InvolvedObject.Kind, filter.InvolvedObjectKind) {
			continue
		}
		if filter.InvolvedObjectName != "" && ev.InvolvedObject.Name != filter.InvolvedObjectName {
			continue
		}

		ts := ev.LastTimestamp.Time
		count := ev.Count
		if ev.Series != nil && !ev.Series.LastObservedTime.IsZero() {
			ts = ev.Series.LastObservedTime.Time
			count = ev.Series.Count
		} else if ts.IsZero() {
			ts = ev.EventTime.Time
		}
		obj := ev.InvolvedObject.Kind
		if ev.InvolvedObject.Name != "" {
			obj = obj + "/" + ev.InvolvedObject.Name
		}
		stamp := ""
		if !ts.IsZero() {
			stamp = ts.Format("2006-01-02T15:04:05Z07:00")
		}
		sortable = append(sortable, eventSortItem{
			item: EventItem{
				Type:          ev.Type,
				Reason:        ev.Reason,
				Message:       ev.Message,
				Namespace:     ev.Namespace,
				Object:        obj,
				Count:         count,
				LastTimestamp: stamp,
			},
			ts: ts,
		})
	}

	sort.Slice(sortable, func(i, j int) bool {
		if !sortable[i].ts.Equal(sortable[j].ts) {
			return sortable[i].ts.After(sortable[j].ts)
		}
		if sortable[i].item.LastTimestamp != sortable[j].item.LastTimestamp {
			return sortable[i].item.LastTimestamp > sortable[j].item.LastTimestamp
		}
		if sortable[i].item.Namespace != sortable[j].item.Namespace {
			return sortable[i].item.Namespace < sortable[j].item.Namespace
		}
		return sortable[i].item.Object < sortable[j].item.Object
	})

	total := len(sortable)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	outCount := total
	if outCount > limit {
		outCount = limit
	}
	items := make([]EventItem, outCount)
	for i := 0; i < outCount; i++ {
		items[i] = sortable[i].item
	}

	return &EventsResp{Items: items, Total: total}
}
