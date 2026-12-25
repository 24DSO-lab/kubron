// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/24DSO-lab/kubron/internal/clusterhealth"
)

// KubronConfig — настройки десктопа в config.json: только последний подключённый кластер. Личные настройки
// интерфейса (тема, язык, интервал автообновления) хранятся в браузере и сюда не попадают (ADR-0061); поля
// theme и autoRefreshInterval из старых файлов при чтении игнорируются, а при следующей записи пропадают.
type KubronConfig struct {
	LastActiveCluster string `json:"lastActiveCluster"`
}

type ClusterMeta struct {
	ID               string `json:"id"`
	DisplayName      string `json:"displayName"`
	Icon             string `json:"icon"`
	Color            string `json:"color"`
	KubeconfigFile   string `json:"kubeconfigFile"`
	DefaultNamespace string `json:"defaultNamespace"`
	AddedAt          string `json:"addedAt"`
	ContextName      string `json:"contextName"`
	// Environment — метка окружения (dev, test, stage, prod); пусто, если не задана.
	Environment string `json:"environment"`
	// TeamID — команда-владелец; пусто для Organization-owned и локальных Desktop clusters.
	TeamID string `json:"teamId,omitempty"`
	// OrganizationOwned explicitly selects the Organization as cluster owner in service storage.
	// It is separate from TeamID omission, which retains the legacy default-Team behavior.
	OrganizationOwned bool `json:"organizationOwned,omitempty"`
	// Mode — способ подключения: kubeconfig (пусто), in-cluster, oidc-password (только сервисное хранилище).
	Mode string `json:"mode,omitempty"`
	// ArgoURL — опубликованный адрес Argo CD; пусто — открытие через port-forward или прокси (ADR-0017).
	ArgoURL string `json:"argoUrl,omitempty"`
}

type ClusterStatus struct {
	ClusterMeta
	Connected bool `json:"connected"`
	Active    bool `json:"active"`
	// AuthRequired — кластер с личным входом, и у пользователя нет действующего входа: нужно войти. Это не то же
	// самое, что «недоступен» (Health): адрес и TLS проверяются отдельно и входа не требуют.
	AuthRequired bool `json:"authRequired"`
	// Error — причина недоступности (пусто, пока кластер в порядке или не проверялся).
	Error string `json:"error"`
	// Health — результат фоновой проверки соединения (3.6); nil, пока проверки не было
	// (десктоп монитор не запускает).
	Health *clusterhealth.Health `json:"health,omitempty"`
}

// dataDirOverride — каталог данных, заданный явно (kubron-server: --data-dir / KUBRON_DATA_DIR).
var dataDirOverride atomic.Pointer[string]

// SetKubronDir задаёт каталог данных вместо ~/.kubron; пустая строка возвращает умолчание.
// Вызывается один раз при старте сервера, до открытия хранилищ. Десктоп его не вызывает и
// переменные окружения для каталога данных не читает: общий терминал с выставленной
// переменной не должен подменять данные пользователя.
func SetKubronDir(dir string) {
	if dir == "" {
		dataDirOverride.Store(nil)
		return
	}
	dataDirOverride.Store(&dir)
}

// GetKubronDir — каталог данных Kubron: заданный через SetKubronDir, иначе ~/.kubron.
func GetKubronDir() string {
	if dir := dataDirOverride.Load(); dir != nil {
		return *dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".kubron")
}

func getClustersDir() string {
	return filepath.Join(GetKubronDir(), "clusters")
}

func getConfigPath() string {
	return filepath.Join(GetKubronDir(), "config.json")
}

func InitKubronDir() error {
	dirs := []string{GetKubronDir(), getClustersDir()}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}
	return nil
}

// configMu сериализует чтение и read-modify-write config.json внутри процесса.
var configMu sync.Mutex

// LoadKubronConfig читает config.json. Нет файла — пустая настройка без ошибки; нечитаемый или повреждённый
// файл — ошибка, чтобы вызывающий не принял значения по умолчанию за сохранённые.
func LoadKubronConfig() (*KubronConfig, error) {
	configMu.Lock()
	defer configMu.Unlock()
	return loadKubronConfig()
}

// loadKubronConfig выполняет чтение, пока вызывающий владеет configMu.
func loadKubronConfig() (*KubronConfig, error) {
	data, err := os.ReadFile(getConfigPath())
	if errors.Is(err, fs.ErrNotExist) {
		return &KubronConfig{}, nil
	}
	if err != nil {
		return nil, err
	}
	var config KubronConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return &config, nil
}

// SetLastActiveCluster запоминает последний подключённый кластер (только десктоп; в вебе он у каждой сессии свой).
// Запись атомарная: при сбое остаётся прежний файл, а не наполовину записанный. Повреждённый файл заменяется:
// в нём нет ничего, кроме этой настройки.
func SetLastActiveCluster(clusterID string) error {
	configMu.Lock()
	defer configMu.Unlock()
	config, err := loadKubronConfig()
	if err != nil {
		slog.Warn("settings: the saved settings could not be read and will be replaced", "error", err)
		config = &KubronConfig{}
	}
	config.LastActiveCluster = clusterID
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(getConfigPath(), data, 0600)
}

// SaveClusterMeta сохраняет метаданные кластера (kubeconfig не меняется).
func SaveClusterMeta(meta *ClusterMeta) error {
	if !validClusterID(meta.ID) {
		return fmt.Errorf("invalid cluster ID %q", meta.ID)
	}
	return clusterStore.Save(meta, nil)
}

// validClusterID отсекает идентификаторы, которые могли бы выйти за пределы каталога кластеров.
func validClusterID(id string) bool {
	return clusterIDRe.MatchString(id)
}

func LoadClusterMeta(id string) (*ClusterMeta, error) {
	if !validClusterID(id) {
		return nil, fmt.Errorf("invalid cluster ID %q", id)
	}
	return clusterStore.Get(id)
}

func ListClusters() ([]ClusterMeta, error) {
	return clusterStore.List()
}

// AddClusterFromFile копирует kubeconfig из файла в каталог Kubron и регистрирует кластер.
func AddClusterFromFile(sourcePath string, settings ClusterSettings) (*ClusterMeta, error) {
	if err := InitKubronDir(); err != nil {
		return nil, err
	}

	data, err := readKubeconfigFile(sourcePath)
	if err != nil {
		return nil, err
	}

	return addClusterFromData(data, settings, "")
}

// AddClusterFromText регистрирует кластер по тексту kubeconfig.
func AddClusterFromText(kubeconfigText string, settings ClusterSettings) (*ClusterMeta, error) {
	return AddClusterFromTextToTeam(kubeconfigText, settings, "")
}

// AddClusterFromTextToTeam — AddClusterFromText с владельцем-командой (пусто — команда по умолчанию).
// Файловое хранилище команды не знает и поле игнорирует.
func AddClusterFromTextToTeam(kubeconfigText string, settings ClusterSettings, teamID string) (*ClusterMeta, error) {
	if err := InitKubronDir(); err != nil {
		return nil, err
	}
	if len(kubeconfigText) > maxKubeconfigBytes {
		return nil, errKubeconfigTooLarge
	}

	return addClusterFromData([]byte(kubeconfigText), settings, teamID)
}

// addClusterFromData регистрирует кластер. settings.SharedAccount — общая учётная запись команды (ModeTeamAccount):
// сам вход здесь не выполняется, его вводит администратор при первом подключении (брокер, ScopeTeam).
func addClusterFromData(data []byte, settings ClusterSettings, teamID string) (*ClusterMeta, error) {
	if settings.OrganizationOwned && teamID != "" {
		return nil, errors.New("Organization-owned cluster cannot have a Team owner")
	}
	settings, err := settings.normalize("")
	if err != nil {
		return nil, err
	}

	// Сначала проверяем kubeconfig: с битым файлом кластер всё равно не подключится.
	cfg, err := parseKubeconfig(data)
	if err != nil {
		return nil, err
	}
	contextName, err := pickContext(cfg, settings.ContextName)
	if err != nil {
		return nil, err
	}

	if err := CheckKubeconfigPolicy(cfg, contextName); err != nil {
		return nil, err
	}

	mode, err := modeForSettings("", settings, teamID, contextSignsIn(cfg, contextName))
	if err != nil {
		return nil, err
	}

	id := uniqueClusterID(settings.DisplayName)

	meta := &ClusterMeta{
		ID:                id,
		DisplayName:       settings.DisplayName,
		Icon:              settings.Icon,
		Color:             settings.Color,
		Environment:       settings.Environment,
		DefaultNamespace:  settings.DefaultNamespace,
		ArgoURL:           settings.ArgoURL,
		KubeconfigFile:    id + ".kubeconfig",
		AddedAt:           time.Now().Format(time.RFC3339),
		ContextName:       contextName,
		TeamID:            teamID,
		OrganizationOwned: settings.OrganizationOwned,
		Mode:              mode,
	}

	// Хранилище записывает kubeconfig и метаданные вместе: при сбое не остаётся полузаписанного кластера.
	if err := clusterStore.Save(meta, data); err != nil {
		return nil, err
	}
	// The service store may apply the legacy default-Team owner. Return the trusted persisted metadata,
	// not the pre-save request object, so callers never confuse an omitted TeamID with Organization ownership.
	stored, err := clusterStore.Get(id)
	if err != nil || stored == nil {
		return nil, errors.New("cluster was saved but its trusted owner could not be reloaded")
	}
	return stored, nil
}

func DeleteCluster(id string) error {
	if !validClusterID(id) {
		return fmt.Errorf("invalid cluster ID %q", id)
	}
	if err := clusterStore.Delete(id); err != nil {
		return err
	}
	// Токен Argo CD API принадлежит кластеру: после удаления кластера он не должен оставаться на диске.
	if err := deleteArgoToken(id); err != nil {
		return err
	}
	return nil
}

// GetClusterKubeconfigPath — путь к файлу kubeconfig кластера; пусто, если кластера нет или хранилище
// не файловое (тогда kubeconfig читается через ClusterStore.Kubeconfig).
func GetClusterKubeconfigPath(id string) string {
	if p, ok := clusterStore.(kubeconfigPather); ok {
		return p.KubeconfigPath(id)
	}
	return ""
}

func sanitizeID(name string) string {
	result := ""
	for _, c := range name {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			result += string(c)
		} else if c == ' ' {
			result += "-"
		}
	}
	if len(result) > 50 {
		result = result[:50]
	}
	return result
}
