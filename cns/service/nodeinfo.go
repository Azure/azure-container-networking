// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"fmt"

	"github.com/Azure/azure-container-networking/cns/imds"
	"github.com/Azure/azure-container-networking/crd/multitenancy"
	mtv1alpha1 "github.com/Azure/azure-container-networking/crd/multitenancy/api/v1alpha1"
	"github.com/Azure/azure-container-networking/nmagent"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func createOrUpdateNodeInfoCRD(ctx context.Context, restConfig *rest.Config, node *corev1.Node) error {
	imdsCli := imds.NewClient()

	nmaConfig, err := nmagent.NewConfig("")
	if err != nil {
		return errors.Wrap(err, "failed to create nmagent config")
	}
	nmaCli, err := nmagent.NewClient(nmaConfig)
	if err != nil {
		return errors.Wrap(err, "failed to create nmagent client")
	}

	directcli, err := client.New(restConfig, client.Options{Scheme: multitenancy.Scheme})
	if err != nil {
		return errors.Wrap(err, "failed to create ctrl client")
	}

	nodeInfoCli := &multitenancy.NodeInfoClient{
		Cli: directcli,
	}

	return buildAndCreateNodeInfo(ctx, imdsCli, nmaCli, nodeInfoCli, node)
}

// VMUniqueIDGetter is an interface for getting VM unique ID from IMDS
type VMUniqueIDGetter interface {
	GetVMUniqueID(ctx context.Context) (string, error)
}

// HomeAzGetter is an interface for getting HomeAZ from NMAgent
type HomeAzGetter interface {
	GetHomeAz(ctx context.Context) (nmagent.AzResponse, error)
}

// NodeInfoCreator is an interface for creating/updating NodeInfo CRD
type NodeInfoCreator interface {
	CreateOrUpdate(ctx context.Context, nodeInfo *mtv1alpha1.NodeInfo, fieldOwner string) error
}

// buildAndCreateNodeInfo builds the NodeInfo spec with VMUniqueID and HomeAZ and creates/updates the CRD
func buildAndCreateNodeInfo(ctx context.Context, imdsCli VMUniqueIDGetter, nmaCli HomeAzGetter, nodeInfoCli NodeInfoCreator, node *corev1.Node) error {
	vmUniqueID, err := imdsCli.GetVMUniqueID(ctx)
	if err != nil {
		return errors.Wrap(err, "error getting vm unique ID from imds")
	}

	nodeInfoSpec := mtv1alpha1.NodeInfoSpec{
		VMUniqueID: vmUniqueID,
	}

	homeAzResponse, err := nmaCli.GetHomeAz(ctx)
	if err != nil {
		return errors.Wrap(err, "getting HomeAZ from NMAgent")
	} else if homeAzResponse.HomeAz > 0 {
		nodeInfoSpec.HomeAZ = fmt.Sprintf("AZ%02d", homeAzResponse.HomeAz)
	}

	nodeInfo := &mtv1alpha1.NodeInfo{
		ObjectMeta: metav1.ObjectMeta{
			Name: node.Name,
		},
		Spec: nodeInfoSpec,
	}

	if err := controllerutil.SetOwnerReference(node, nodeInfo, multitenancy.Scheme); err != nil {
		return errors.Wrap(err, "failed to set nodeinfo owner reference to node")
	}

	if err := nodeInfoCli.CreateOrUpdate(ctx, nodeInfo, "azure-cns"); err != nil {
		return errors.Wrap(err, "error ensuring nodeinfo CRD exists and is up-to-date")
	}

	return nil
}
