# acnpublic: acnpublic.azurecr.io
# general cilium variables
DIR 									?= 1.18
CILIUM_VERSION_TAG               		?= v1.18.16-261107
CILIUM_IMAGE_REGISTRY           		?= mcr.microsoft.com/containernetworking
IPV6_IMAGE_REGISTRY						?= mcr.microsoft.com/containernetworking
IPV6_HP_BPF_VERSION               		?= v0.0.3-0
CILIUM_LOG_COLLECTOR_IMAGE_REGISTRY 	?= mcr.microsoft.com/containernetworking
CILIUM_LOG_COLLECTOR_VERSION_TAG 		?= v0.0.7-0
CILIUM_LOG_COLLECTOR_IMAGE				?= $(CILIUM_LOG_COLLECTOR_IMAGE_REGISTRY)/cilium-log-collector:$(CILIUM_LOG_COLLECTOR_VERSION_TAG)
CILIUM_NIGHTLY_VERSION_TAG 				?= cilium-nightly-pipeline
WAIT_FOR_CILIUM						?= true

# ebpf cilium variables
EBPF_CILIUM_DIR				     		?= 1.18
# we don't use CILIUM_VERSION_TAG or CILIUM_IMAGE_REGISTRY because we want to use the version supported by ebpf
EBPF_CILIUM_IMAGE_REGISTRY           	?= mcr.microsoft.com/containernetworking
IPV6_HP_BPF_VERSION               		?= v0.0.3-0
IPV6_IMAGE_REGISTRY           			?= mcr.microsoft.com/containernetworking
EBPF_CILIUM_VERSION_TAG               	?= v1.18.16-261107
AZURE_IPTABLES_MONITOR_IMAGE_REGISTRY	?= mcr.microsoft.com/containernetworking
AZURE_IPTABLES_MONITOR_TAG          	?= v0.0.9-0
AZURE_IPTABLES_MONITOR_IMAGE			?= $(AZURE_IPTABLES_MONITOR_IMAGE_REGISTRY)/azure-iptables-monitor:$(AZURE_IPTABLES_MONITOR_TAG)
AZURE_IP_MASQ_MERGER_IMAGE_REGISTRY		?= mcr.microsoft.com/containernetworking
AZURE_IP_MASQ_MERGER_TAG            	?= v0.0.5-0
AZURE_IP_MASQ_MERGER_IMAGE				?= $(AZURE_IP_MASQ_MERGER_IMAGE_REGISTRY)/azure-ip-masq-merger:$(AZURE_IP_MASQ_MERGER_TAG)

# so we can use in envsubst
export IPV6_IMAGE_REGISTRY
export IPV6_HP_BPF_VERSION
export CILIUM_VERSION_TAG
export CILIUM_IMAGE_REGISTRY
export CILIUM_LOG_COLLECTOR_VERSION_TAG
export CILIUM_LOG_COLLECTOR_IMAGE_REGISTRY
export CILIUM_LOG_COLLECTOR_IMAGE
export CILIUM_NIGHTLY_VERSION_TAG

# ebpf
export AZURE_IPTABLES_MONITOR_IMAGE_REGISTRY
export AZURE_IPTABLES_MONITOR_TAG
export AZURE_IPTABLES_MONITOR_IMAGE
export AZURE_IP_MASQ_MERGER_IMAGE_REGISTRY
export AZURE_IP_MASQ_MERGER_TAG
export AZURE_IP_MASQ_MERGER_IMAGE

# print variable targets
print-cilium-vars:
	@echo "DIR: $(DIR)"
	@echo "CILIUM_IMAGE_REGISTRY: $(CILIUM_IMAGE_REGISTRY)"
	@echo "CILIUM_VERSION_TAG: $(CILIUM_VERSION_TAG)"

print-cilium-nightly-vars:
	@echo "CILIUM_IMAGE_REGISTRY: $(CILIUM_IMAGE_REGISTRY)"
	@echo "CILIUM_NIGHTLY_VERSION_TAG: $(CILIUM_NIGHTLY_VERSION_TAG)"

print-cilium-dualstack-vars: print-cilium-vars
	@echo "IPV6_IMAGE_REGISTRY: $(IPV6_IMAGE_REGISTRY)"
	@echo "IPV6_HP_BPF_VERSION: $(IPV6_HP_BPF_VERSION)"

print-ebpf-cilium-vars:
	@echo "EBPF_CILIUM_DIR: $(EBPF_CILIUM_DIR)"
	@echo "EBPF_CILIUM_IMAGE_REGISTRY: $(EBPF_CILIUM_IMAGE_REGISTRY)"
	@echo "EBPF_CILIUM_VERSION_TAG: $(EBPF_CILIUM_VERSION_TAG)"
	@echo "AZURE_IPTABLES_MONITOR_IMAGE: $(AZURE_IPTABLES_MONITOR_IMAGE)"
	@echo "AZURE_IP_MASQ_MERGER_IMAGE: $(AZURE_IP_MASQ_MERGER_IMAGE)"

wait-for-cilium:
ifeq ($(WAIT_FOR_CILIUM),true)
	cilium status --wait --wait-duration 20m
else
	@echo "Skipping Cilium readiness check"
endif

# vanilla cilium deployment
deploy-cilium-config:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-config/cilium-config.yaml

deploy-cilium-agent:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-agent/files
	envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY}' < ../../test/integration/manifests/cilium/v$(DIR)/cilium-agent/templates/daemonset.yaml | kubectl apply --server-side -f -

# patch cilium agent (assuming deployed) with server-side applied cilium log collector container
add-cilium-log-collector:
	@echo "CILIUM_LOG_COLLECTOR_IMAGE: $(CILIUM_LOG_COLLECTOR_IMAGE)"
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-log-collector/cilium-log-collector-configmap.yaml
	envsubst '$${CILIUM_LOG_COLLECTOR_IMAGE}' < ../../test/integration/manifests/cilium/v$(DIR)/cilium-log-collector/daemonset-patch.yaml | kubectl apply --server-side --field-manager=cilium-log-collector -f -
	kubectl rollout restart ds cilium -n kube-system

# deploy disable configmap to disable cilium log collector
disable-cilium-log-collector:
	kubectl apply --server-side --field-manager=cilium-log-collector -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-log-collector/disable-cilium-log-collector.yaml

# remove disable configmap to enable cilium log collector
enable-cilium-log-collector:
	kubectl delete configmap disable-cilium-log-collector -n kube-system --ignore-not-found=true

deploy-cilium-operator:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-operator/files
	envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY}' < ../../test/integration/manifests/cilium/v$(DIR)/cilium-operator/templates/deployment.yaml | kubectl apply --server-side -f -

deploy-cilium: print-cilium-vars deploy-cilium-config deploy-cilium-agent deploy-cilium-operator wait-for-cilium

# cilium with hubble deployment
deploy-cilium-config-hubble:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-config/cilium-config-hubble.yaml

deploy-cilium-hubble: print-cilium-vars deploy-cilium-config-hubble deploy-cilium-agent deploy-cilium-operator wait-for-cilium

# deploys the hubble components
deploy-hubble: print-cilium-vars
	kubectl apply -f ../../test/integration/manifests/cilium/hubble/hubble-peer-svc.yaml
	kubectl apply -f ../../test/integration/manifests/cilium/v${DIR}/cilium-config/cilium-config-hubble.yaml

# cilium nightly deployment
deploy-cilium-config-nightly:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/cilium-nightly-config.yaml

deploy-cilium-agent-nightly:
	CILIUM_VERSION_TAG=$(CILIUM_NIGHTLY_VERSION_TAG) \
		envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY}' < ../../test/integration/manifests/cilium/daemonset.yaml | kubectl apply --server-side -f -
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/cilium-nightly-agent

deploy-cilium-operator-nightly:
	CILIUM_VERSION_TAG=$(CILIUM_NIGHTLY_VERSION_TAG) \
		envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY}' < ../../test/integration/manifests/cilium/deployment.yaml | kubectl apply --server-side -f -
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/cilium-nightly-operator

deploy-cilium-nightly: print-cilium-nightly-vars deploy-cilium-config-nightly deploy-cilium-agent-nightly deploy-cilium-operator-nightly wait-for-cilium

# cilium dualstack deployment
deploy-cilium-config-dualstack:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-config/cilium-config-dualstack.yaml

deploy-cilium-agent-dualstack:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-agent/files
	envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY},$${IPV6_IMAGE_REGISTRY},$${IPV6_HP_BPF_VERSION}' < ../../test/integration/manifests/cilium/v$(DIR)/cilium-agent/templates/daemonset-dualstack.yaml | kubectl apply --server-side -f -

deploy-cilium-operator-dualstack:
	kubectl apply --server-side -f ../../test/integration/manifests/cilium/v$(DIR)/cilium-operator/files
	envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY}' < ../../test/integration/manifests/cilium/v$(DIR)/cilium-operator/templates/deployment.yaml | kubectl apply --server-side -f -

deploy-cilium-dualstack: print-cilium-dualstack-vars deploy-cilium-config-dualstack deploy-cilium-agent-dualstack deploy-cilium-operator-dualstack wait-for-cilium

# ebpf
deploy-common-ebpf-cilium:
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/cilium-agent/files/
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/cilium-operator/files/
# set cilium version tag and registry here so they are visible as env vars to envsubst
	CILIUM_VERSION_TAG=$(EBPF_CILIUM_VERSION_TAG) CILIUM_IMAGE_REGISTRY=$(EBPF_CILIUM_IMAGE_REGISTRY) \
		envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY},$${IPV6_HP_BPF_VERSION},$${IPV6_IMAGE_REGISTRY}' < \
		../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/cilium-operator/templates/deployment.yaml \
		| kubectl apply -f -
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/common/ciliumclusterwidenetworkpolicies.yaml
	@kubectl wait --for=condition=Established crd/ciliumclusterwidenetworkpolicies.cilium.io
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/common/

deploy-ebpf-dualstack-cilium: print-ebpf-cilium-vars deploy-common-ebpf-cilium
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/dualstack/static/
	CILIUM_VERSION_TAG=$(EBPF_CILIUM_VERSION_TAG) CILIUM_IMAGE_REGISTRY=$(EBPF_CILIUM_IMAGE_REGISTRY) \
                envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY},$${IPV6_HP_BPF_VERSION},$${IPV6_IMAGE_REGISTRY},$${AZURE_IPTABLES_MONITOR_IMAGE},$${AZURE_IP_MASQ_MERGER_IMAGE}' < \
                ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/dualstack/cilium.yaml \
                | kubectl apply -f -
	@$(MAKE) wait-for-cilium

deploy-ebpf-overlay-cilium: print-ebpf-cilium-vars deploy-common-ebpf-cilium
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/overlay/static/
	CILIUM_VERSION_TAG=$(EBPF_CILIUM_VERSION_TAG) CILIUM_IMAGE_REGISTRY=$(EBPF_CILIUM_IMAGE_REGISTRY) \
		envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY},$${IPV6_HP_BPF_VERSION},$${AZURE_IPTABLES_MONITOR_IMAGE},$${AZURE_IP_MASQ_MERGER_IMAGE}' < \
		../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/overlay/cilium.yaml \
		| kubectl apply -f -
	@$(MAKE) wait-for-cilium

deploy-ebpf-podsubnet-cilium: print-ebpf-cilium-vars deploy-common-ebpf-cilium
	@kubectl apply -f ../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/podsubnet/static/
# ebpf podsubnet does not have ip masq merger 
	CILIUM_VERSION_TAG=$(EBPF_CILIUM_VERSION_TAG) CILIUM_IMAGE_REGISTRY=$(EBPF_CILIUM_IMAGE_REGISTRY) \
		envsubst '$${CILIUM_VERSION_TAG},$${CILIUM_IMAGE_REGISTRY},$${IPV6_HP_BPF_VERSION},$${AZURE_IPTABLES_MONITOR_IMAGE}' < \
		../../test/integration/manifests/cilium/v$(EBPF_CILIUM_DIR)/ebpf/podsubnet/cilium.yaml \
		| kubectl apply -f -
	@$(MAKE) wait-for-cilium

# azure cni with cilium operator-managed ip pools; no cilium agent or cns
CILIUM_POOL_DIR		= ../../test/integration/manifests/cilium-pool
CNI_IMAGE			?= acnpublic.azurecr.io/azure-cni:$(shell $(MAKE) -s -C ../.. cni-version)

deploy-cilium-pool-operator:
	kubectl apply --server-side -f $(CILIUM_POOL_DIR)/cilium-operator/files
	export AZURE_SUBSCRIPTION_ID=$$($(AZCLI) account show --query id -o tsv) && \
	export AZURE_RESOURCE_GROUP=$$($(AZCLI) aks show -n $(CLUSTER) -g $(GROUP) --query nodeResourceGroup -o tsv) && \
	export AZURE_USER_ASSIGNED_IDENTITY_ID=$$($(AZCLI) aks show -n $(CLUSTER) -g $(GROUP) --query identityProfile.kubeletidentity.clientId -o tsv) && \
	for f in $(CILIUM_POOL_DIR)/cilium-operator/templates/*.yaml; do \
		envsubst '$${AZURE_SUBSCRIPTION_ID},$${AZURE_RESOURCE_GROUP},$${AZURE_USER_ASSIGNED_IDENTITY_ID}' < $$f | kubectl apply --server-side -f - || exit 1; \
	done
	kubectl rollout status deployment/cilium-operator -n kube-system --timeout=10m
	timeout 5m sh -c 'until kubectl get crd ciliumnodes.cilium.io >/dev/null 2>&1; do sleep 5; done'
	kubectl wait --for=condition=Established crd/ciliumnodes.cilium.io --timeout=5m

# the conflist and nic ids are node-specific inputs that the daemonset fills in per node
deploy-azure-cilium-ipam:
	@echo "CNI_IMAGE: $(CNI_IMAGE)"
	WORK=$$(mktemp -d) && \
	bash ../../cni/scripts/gen-transparent-tunnel-conflist.sh ../../cni/azure-linux.conflist $$WORK/transparent-tunnel.conflist && \
	jq --arg master eth0 --slurpfile settings $(CILIUM_POOL_DIR)/azure-cilium-ipam/ipam-settings.json \
		'.plugins |= map(if .type == "azure-vnet" then .master = $$master | .ipam = {"type":"azure-cilium-ipam","cilium":$$settings[0]} else . end)' \
		$$WORK/transparent-tunnel.conflist > $$WORK/10-azure.conflist && \
	kubectl create configmap azure-cilium-ipam-config -n kube-system --from-file=$$WORK/10-azure.conflist \
		--dry-run=client -o yaml | kubectl apply --server-side -f - && \
	NODE_GROUP=$$($(AZCLI) aks show -n $(CLUSTER) -g $(GROUP) --query nodeResourceGroup -o tsv) && \
	$(AZCLI) vm list -g $$NODE_GROUP --query "[].join('=', [name, networkProfile.networkInterfaces[0].id])" -o tsv \
		| sed 's/^/--from-literal=/' | xargs kubectl create configmap azure-cilium-ipam-nics -n kube-system --dry-run=client -o yaml \
		| kubectl apply --server-side -f - && \
	rm -rf $$WORK
# pod ips are nic secondaries outside the load balancer backend pool, so egress is masqueraded to the node ip
	kubectl apply --server-side -f $(CILIUM_POOL_DIR)/ip-masq-agent/config.yaml -f ../../test/integration/manifests/ip-masq-agent/ip-masq-agent.yaml
	kubectl apply --server-side -f $(CILIUM_POOL_DIR)/azure-cilium-ipam/files
	CNI_IMAGE=$(CNI_IMAGE) envsubst '$${CNI_IMAGE}' < $(CILIUM_POOL_DIR)/azure-cilium-ipam/templates/daemonset.yaml | kubectl apply --server-side -f -
	kubectl rollout status daemonset/azure-cilium-ipam -n kube-system --timeout=15m
	kubectl wait --for=condition=Ready nodes --all --timeout=10m

deploy-cilium-pool: deploy-cilium-pool-operator deploy-azure-cilium-ipam
