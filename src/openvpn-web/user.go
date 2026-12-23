package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/gavintan/gopkg/aes"
	"github.com/microcosm-cc/bluemonday"
	"github.com/spf13/viper"
	"gorm.io/gorm"
)

type User struct {
	ID           uint       `gorm:"primarykey" json:"id" form:"id" uri:"id"`
	Username     string     `gorm:"uniqueIndex;column:username" json:"username" form:"username"`
	Password     string     `form:"password" json:"password"`
	IsEnable     *bool      `gorm:"default:true" form:"isEnable" json:"isEnable"`
	Name         string     `json:"name" form:"name"`
	Email        string     `json:"email" form:"email"`
	Gid          uint       `gorm:"default:1" json:"gid" form:"gid"`
	ExpireDate   string     `gorm:"default:NULL" json:"expireDate" form:"expireDate"`
	IpAddr       string     `gorm:"uniqueIndex;default:NULL" json:"ipAddr" form:"ipAddr"`
	OvpnConfig   string     `json:"ovpnConfig" form:"ovpnConfig"`
	MfaSecret    string     `json:"mfaSecret" form:"mfaSecret"`
	IsFirstLogin *bool      `gorm:"default:true" form:"isFirstLogin" json:"isFirstLogin"`
	LastLoginAt  *time.Time `json:"lastLoginAt,omitempty" form:"lastLoginAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt,omitempty" form:"createdAt,omitempty"`
	UpdatedAt    time.Time  `json:"updatedAt,omitempty" form:"updatedAt,omitempty"`
}

func queueClientIP(dataDir, username, ipAddr string) error {
	destination := queuedClientIPPath(dataDir, username)
	if ipAddr == "" {
		err := os.Remove(destination)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	tmp, err := os.CreateTemp(dataDir, ".ovip-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.WriteString(ipAddr); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	return os.Rename(tmpPath, destination)
}

func queuedClientIPPath(dataDir, username string) string {
	usernameHash := sha256.Sum256([]byte(username))
	return path.Join(dataDir, fmt.Sprintf(".ovip-%x", usernameHash))
}

func (u *User) BeforeSave(tx *gorm.DB) (err error) {
	p := bluemonday.UGCPolicy()

	val := reflect.ValueOf(u).Elem()
	for i := 0; i < val.NumField(); i++ {
		if val.Type().Field(i).Name == "Password" {
			continue
		}

		fieldVal := val.Field(i)
		if fieldVal.Kind() == reflect.String && fieldVal.CanSet() {
			rawStr := val.Field(i).String()
			val.Field(i).SetString(p.Sanitize(rawStr))
		}
	}

	if u.Password != "" {
		ep, _ := aes.AesEncrypt(u.Password, secretKey)
		tx.Statement.SetColumn("Password", ep)
	}

	return nil
}

func (u *User) AfterFind(tx *gorm.DB) (err error) {
	dp, err := aes.AesDecrypt(u.Password, secretKey)
	if err == nil {
		u.Password = dp
	}

	return
}

func (u *User) All() []User {
	var users []User

	result := db.WithContext(context.Background()).Find(&users)
	if result.Error != nil {
		logger.Error(context.Background(), result.Error.Error())
		return []User{}
	}

	return users
}

func (u *User) Get(id string) User {
	result := db.First(&u, id)
	if result.Error != nil {
		logger.Error(context.Background(), result.Error.Error())
		return User{}
	}

	return *u
}

func (u *User) Create() error {
	if u.Username == "" || u.Password == "" {
		return fmt.Errorf("非法请求")
	}

	if u.Username == adminUsername {
		return fmt.Errorf("用户名与系统账户冲突")
	}

	result := db.Create(&u)
	return result.Error
}

func (u *User) Update() error {
	result := db.Model(&u).Updates(&u)
	return result.Error
}

func (u *User) Delete(id string) error {
	result := db.Unscoped().Delete(&User{}, id)
	return result.Error
}

func (u *User) UpdatePassword() error {
	result := db.Model(&u).Updates(User{Password: u.Password})
	return result.Error
}

func (u *User) Login(clogin bool) error {
	user := u.Username
	pass := u.Password
	commonName := u.OvpnConfig

	if clogin {
		if viper.GetInt("system.base.max_duplicate_login") > 0 {
			data, err := os.ReadFile(path.Join(ovData, "openvpn-status.log"))
			if err != nil {
				logger.Error(context.Background(), err.Error())
			}

			loginCount := 0
			for _, v := range strings.Split(string(data), "\n") {
				cdSlice := strings.Split(v, "\t")

				if cdSlice[0] == "CLIENT_LIST" {
					if cdSlice[9] == user {
						loginCount++
					}
				}
			}

			if loginCount >= viper.GetInt("system.base.max_duplicate_login") {
				return fmt.Errorf("用户已登录数量超过限制")
			}
		}
	}

	if ldapAuth {
		l, err := InitLdap()
		if err != nil {
			return err
		}

		return l.Auth(clogin, user, pass, commonName)
	} else {
		result := db.First(&u, "username = ?", user)

		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return fmt.Errorf("用户名不存在")
		}

		if !*u.IsEnable {
			return fmt.Errorf("账号已禁用")
		}

		if u.ExpireDate != "" {
			ed, _ := time.Parse("2006-01-02", u.ExpireDate)
			if ed.Before(time.Now()) {
				return fmt.Errorf("账号已过期")
			}
		}

		if clogin {
			if u.MfaSecret != "" && !strings.HasPrefix(pass, "SCRV1:") {
				return fmt.Errorf("未获取到MFA验证码")
			}

			var passcode string
			if strings.HasPrefix(pass, "SCRV1:") {
				parts := strings.Split(pass, ":")
				if len(parts) == 3 {
					p, err := base64.StdEncoding.DecodeString(parts[1])
					if err != nil {
						return fmt.Errorf("passwd解码错误：%w", err)
					}

					pass = string(p)

					k, err := base64.StdEncoding.DecodeString(parts[2])
					if err != nil {
						return fmt.Errorf("key解码错误：%w", err)
					}

					passcode = string(k)
				}
			}

			if u.MfaSecret != "" {
				vaild := ValidateMfa(passcode, u.MfaSecret)
				if !vaild {
					return fmt.Errorf("MFA验证失败")
				}
			}
		}

		if subtle.ConstantTimeCompare([]byte(u.Password), []byte(pass)) != 1 {
			return fmt.Errorf("密码错误")
		}

		if clogin {
			if viper.GetBool("system.base.validate_client_config") {
				if commonName != strings.TrimSuffix(u.OvpnConfig, ".ovpn") {
					return fmt.Errorf("使用非法配置文件登录")
				}
			}

			if err := queueClientIP(ovData, u.Username, u.IpAddr); err != nil {
				return fmt.Errorf("保存客户端固定 IP 失败: %w", err)
			}

			var ovconfig sql.NullString
			db.Raw(`
				WITH RECURSIVE group_up AS (
					SELECT
						id,
						parent_id,
						config,
						0 AS level
					FROM "group"
					WHERE id = ?
			
					UNION ALL
			
					SELECT
						g.id,
						g.parent_id,
						g.config,
						gu.level + 1
					FROM "group" g
					JOIN group_up gu ON g.id = gu.parent_id
				)
				SELECT GROUP_CONCAT(REPLACE(config, '\n', CHAR(10)), CHAR(10)) AS configs
				FROM group_up
				WHERE config IS NOT NULL
			`, u.Gid).Scan(&ovconfig)

			if ovconfig.Valid {
				os.WriteFile(path.Join(ovData, ".ovc"), []byte(ovconfig.String), 0644)
			}
		}

		db.Model(&u).Update("last_login_at", time.Now())

		return nil
	}
}

func (u User) Info() User {
	if u.Username != "" {
		db.First(&u, "username = ?", u.Username)
	} else {
		db.First(&u)
	}

	return u
}

func (u *User) GetGroups() []Group {
	var groups []Group

	db.Raw(`
		WITH RECURSIVE group_tree AS (
			SELECT g.*
			FROM "group" g
			INNER JOIN user u ON u.gid = g.id
			WHERE u.username = ?

			UNION ALL

			SELECT g.*
			FROM "group" g
			INNER JOIN group_tree gt ON g.id = gt.parent_id
		)
		SELECT DISTINCT id FROM group_tree
	`, u.Username).Scan(&groups)

	return groups
}

func (User) TableName() string {
	return "user"
}
