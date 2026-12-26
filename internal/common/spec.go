// Copyright (C) 2026 The OpenEverest Contributors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package common defines shared constants for the PXC provider.
package common

// Component name constants for PXC.
// These are used throughout the reconciliation code to reference
// components by name consistently.
const (
	ComponentEngine = "engine"
	ComponentProxy  = "proxy"
	ComponentBackup = "backup"
)

// Values of the engine's storageReclaimPolicy parameter.
const (
	StorageReclaimPolicyRetain = "Retain"
	StorageReclaimPolicyDelete = "Delete"
)

// Proxy type constants supported by the provider.
const (
	ProxyTypeHAProxy  = "haproxy"
	ProxyTypeProxySQL = "proxysql"
)

// ComponentTypeMySQLDExporter is the catalog entry for the metrics exporter
// sidecar; it has no component of its own.
const ComponentTypeMySQLDExporter = "mysqld-exporter"
