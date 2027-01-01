#!/bin/bash
# Init de mysql-prueba (lo ejecuta el entrypoint de la imagen la primera vez; el datadir es tmpfs: cada `up` empieza de
# cero). Carga el snapshot de legado-ref (volumen sv-legado-snapshot, de solo lectura) y crea el usuario de solo lectura
# de la carga con SELECT POR COLUMNA: si una consulta lee una columna de credenciales, MySQL la rechaza
# (02-identidad T7, 03-organizacion T10, 04-catalogo T8, 05-clientes T8, 06-precios-promociones T9, 07-inventario T9; columnas = internal/legado.Columnas, lo comprueba la integración).
set -euo pipefail
if [ ! -s /snapshot/snapshot.sql ]; then
  echo "mysql-prueba: falta el snapshot. Ejecute: task -d ../caracterizacion legado:snapshot" >&2
  exit 1
fi
cliente=(mysql --protocol=socket -uroot -p"${MYSQL_ROOT_PASSWORD}" --default-character-set=utf8mb4)
"${cliente[@]}" sisventas2019 < /snapshot/snapshot.sql
"${cliente[@]}" <<SQL
CREATE USER 'sv_mig_lectura'@'%' IDENTIFIED BY '${SV_MIG_MYSQL_LECTURA_PASSWORD}';
GRANT SELECT (id, name, email, tipo_user_id, empresa_id, activo, borrado, almacen_id) ON sisventas2019.users TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, user_id, nombres, apellido_paterno, apellido_materno, borrado, empresa_id, telefono, tipo_documento_id, documento, activo) ON sisventas2019.datos_users TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, ruc, razonsocial, nombre_comercial, activo, borrado, direccion, telefono, email, activo_cpe, ubigeo, distrito_id, created_at) ON sisventas2019.empresas TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, direccion, empresa_id, activo, borrado, distrito_id, codigo) ON sisventas2019.almacens TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, valor, empresa_id, borrado) ON sisventas2019.configs TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, \`key\`, borrado) ON sisventas2019.tipo_documentos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre) ON sisventas2019.departamentos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, departamento_id) ON sisventas2019.provincias TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, provincia_id) ON sisventas2019.distritos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, empresa_id, fecha, estado, borrado, almacen_id, subtotal_inafecto, subtotal_exonerado, subtotal_afecto, igv, isc, total_monto, cantidad_icbper, monto_icbper) ON sisventas2019.ventas TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, tipo, empresa_id, activo, borrado) ON sisventas2019.tipo_productos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, empresa_id, activo, borrado) ON sisventas2019.marcas TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, presentacion, empresa_id, activo, borrado) ON sisventas2019.presentacions TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, cantidad, abreviatura, empresa_id, activo, borrado) ON sisventas2019.unidads TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, empresa_id, codigo_producto, nombre, composicion, tipo_producto_id, marca_id, presentacion_id, afecto_igv, afecto_isc, tipo_tasa_isc, tasa_isc, activo_lotes, stock_minimo, ubicacion, activo, borrado, precio_unidad, precio_compra) ON sisventas2019.productos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, producto_id, unidad_id, almacen_id, codigo_unidad, activo, borrado, precio, costo_compra) ON sisventas2019.detalle_unidad_productos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, producto_id, almacen_id, cantidad, borrado) ON sisventas2019.stocks TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, producto_id, almacen_id, orden, nombre, fecha_ingreso, fecha_vencimiento, activo_vencimiento, cantidad, activo, borrado) ON sisventas2019.lotes TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, producto_id, almacen_id, lote_id, tipo, cantidad_real, user_id, motivo, fecha, hora, created_at, borrado) ON sisventas2019.retiro_entrada_productos TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, venta_id, producto_id, unidad, cantidad, cantidad_real, precio_venta, descuento, tipo_descuento, precio_total, borrado) ON sisventas2019.detalle_ventas TO 'sv_mig_lectura'@'%';
GRANT SELECT (id, nombre, tipo_documento_id, documento, direccion, telefono, correo1, correo2, empresa_id, activo, borrado) ON sisventas2019.clientes TO 'sv_mig_lectura'@'%';
SQL
echo "mysql-prueba: snapshot cargado y usuario sv_mig_lectura creado"
